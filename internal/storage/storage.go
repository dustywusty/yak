// Package storage defines the coordination operations a Yak database must provide.
// The transaction also owns the records changed by the operation. See ADR-0024.
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var ErrBoardNotFound = errors.New("board not found")

// ErrSnapshotConflict means a derived write conflicted with another commit.
// The caller can rerun the entire materialization on a fresh snapshot.
var ErrSnapshotConflict = errors.New("snapshot conflict")

// Board holds the metadata used to evaluate policy under the board write lock.
type Board struct {
	ID             string
	Name           string
	OwnerActorID   string
	Revision       int64
	PolicyRevision int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type Positions struct {
	Head         int64 // last committed event
	RetainedFrom int64 // first position still available for replay
}

// Event is a durable change to a board. Empty optional IDs mean absent.
type Event struct {
	BoardID, ID, Type, ActorID               string
	CredentialID, RunID, ChannelID, ThreadID string
	ResourceType, ResourceID                 string
	Position, Revision                       int64
	Payload, Facets                          json.RawMessage
	RecordedAt, EffectiveAt                  time.Time
}

// ReceiptKey identifies one actor's request in the board or server namespace.
type ReceiptKey struct {
	ActorID, Namespace, Method, Path, Key string
}

// Receipt identifies the committed resource. The domain regenerates the
// response under current authorization on replay.
type Receipt struct {
	Fingerprint  []byte
	Status       int
	ResourceType string
	ResourceID   string
	CreatedAt    time.Time
	ExpiresAt    time.Time
}

type Reader interface {
	BoardIDs(ctx context.Context) ([]string, error)
	// BoardPositions returns ErrBoardNotFound for a missing board.
	BoardPositions(ctx context.Context, boardID string) (Positions, error)
}

type InboxBoundary struct {
	BoardID, ActorID, HistoryEpoch, PolicyFingerprint string
	Position                                          int64
}

// Materializer can persist the derived records needed to resume a read.
type Materializer interface {
	Reader
	// IssueInboxCursor returns the same opaque token for the same boundary.
	IssueInboxCursor(ctx context.Context, boundary InboxBoundary) (string, error)
}

type Writer interface {
	Reader
	// PruneExpired removes expired receipts and snapshot sessions eligible for cleanup.
	PruneExpired(ctx context.Context) error
	// PruneEvents serializes with board mutations and advances RetainedFrom
	// in the same transaction that removes the corresponding event prefix.
	PruneEvents(ctx context.Context, boardID string, before time.Time) error
	// ReserveReceipt serializes this key until the transaction ends, even
	// when no live receipt exists. In that case it returns (nil, nil).
	ReserveReceipt(ctx context.Context, key ReceiptKey) (*Receipt, error)
	// SaveReceipt requires a key reserved by this transaction.
	SaveReceipt(ctx context.Context, key ReceiptKey, receipt Receipt) error
	// LockBoard returns the latest metadata and head after gaining exclusive
	// write access, or ErrBoardNotFound. Reserve a request key first if present.
	LockBoard(ctx context.Context, boardID string) (Board, int64, error)
	// AppendEvent writes the next position on a locked board. The caller
	// publishes the final head once all events in this mutation are appended.
	AppendEvent(ctx context.Context, event Event) error
	// PublishHead records the final position after event insertion. Waiters
	// may receive a wakeup after commit. Durable events drive replay.
	PublishHead(ctx context.Context, boardID string, head int64) error
}

// Database scopes record operations to one transaction. Handles are valid
// only during their callback. A callback error or panic rolls back. Adapters
// never silently rerun a callback.
type Database interface {
	// View reads one consistent snapshot.
	View(ctx context.Context, fn func(Reader) error) error
	// Update commits the entire mutation, its events, audit and receipt together.
	Update(ctx context.Context, fn func(Writer) error) error
	// Materialize reads one consistent snapshot and atomically persists
	// derived records, such as a snapshot session or an issued inbox cursor.
	Materialize(ctx context.Context, fn func(Materializer) error) error
}
