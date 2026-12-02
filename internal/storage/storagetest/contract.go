// Package storagetest exercises the Yak transaction contract on a real adapter.
package storagetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/internal/storage"
)

// Run needs an existing, exclusively owned board and an actor on that board.
func Run(t *testing.T, db storage.Database, boardID, actorID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	positions := func() storage.Positions {
		t.Helper()
		var result storage.Positions
		err := db.View(ctx, func(tx storage.Reader) error {
			var err error
			result, err = tx.BoardPositions(ctx, boardID)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	before := positions()
	now := time.Now().UTC().Truncate(time.Microsecond)
	key := storage.ReceiptKey{ActorID: actorID, Namespace: boardID, Method: "POST", Path: "/contract", Key: "write"}
	event := storage.Event{
		BoardID: boardID, Position: before.Head + 1, ID: ids.New("evt"), Type: "contract.test",
		ActorID: actorID, ResourceType: "board", ResourceID: boardID, Revision: 1,
		Payload: []byte("{}"), Facets: []byte("[]"), RecordedAt: now, EffectiveAt: now,
	}
	want := storage.Receipt{
		Fingerprint: []byte("contract-test"), Status: 201, ResourceType: "board", ResourceID: boardID,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	var executions atomic.Int32
	write := func(tx storage.Writer) error {
		r, err := tx.ReserveReceipt(ctx, key)
		if err != nil {
			return err
		}
		if r != nil {
			if !bytes.Equal(r.Fingerprint, want.Fingerprint) || r.Status != want.Status ||
				r.ResourceType != want.ResourceType || r.ResourceID != boardID ||
				!r.CreatedAt.Equal(want.CreatedAt) || !r.ExpiresAt.Equal(want.ExpiresAt) {
				return fmt.Errorf("unexpected replay receipt: %+v", r)
			}
			return nil
		}
		b, head, err := tx.LockBoard(ctx, boardID)
		if err != nil {
			return err
		}
		if b.ID != boardID || head != before.Head {
			return fmt.Errorf("locked board %q at %d, want %q at %d", b.ID, head, boardID, before.Head)
		}
		executions.Add(1)
		if err := tx.AppendEvent(ctx, event); err != nil {
			return err
		}
		if err := tx.PublishHead(ctx, boardID, event.Position); err != nil {
			return err
		}
		return tx.SaveReceipt(ctx, key, want)
	}

	abort := errors.New("abort after writing the receipt")
	err := db.Update(ctx, func(tx storage.Writer) error {
		if err := write(tx); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) || positions() != before {
		t.Fatalf("aborted mutation must preserve board positions and return the callback error, got %v", err)
	}

	// Reusing the exact event ID and position also detects a partial rollback.
	executions.Store(0)
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			results <- db.Update(ctx, write)
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if got := positions(); executions.Load() != 1 || got.Head != event.Position || got.RetainedFrom != before.RetainedFrom {
		t.Fatalf("competing retries executed %d times, positions %+v", executions.Load(), got)
	}

	boundary := storage.InboxBoundary{BoardID: boardID, ActorID: actorID, HistoryEpoch: "contract", PolicyFingerprint: "contract"}
	issue := func() string {
		t.Helper()
		var token string
		err := db.Materialize(ctx, func(tx storage.Materializer) error {
			var err error
			token, err = tx.IssueInboxCursor(ctx, boundary)
			return err
		})
		if err != nil || token == "" {
			t.Fatalf("issue cursor: token empty=%t, error=%v", token == "", err)
		}
		return token
	}
	if first, again := issue(), issue(); first != again {
		t.Fatal("the same inbox boundary must retain its issued cursor across transactions")
	}
}
