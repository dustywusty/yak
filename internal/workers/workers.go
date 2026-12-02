// Package workers runs housekeeping: expired idempotency receipts and
// snapshot sessions, and event retention. Correctness never depends on these
// running on time; they only bound storage.
package workers

import (
	"context"
	"log/slog"
	"time"

	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/internal/storage"
)

func Run(ctx context.Context, s *domain.Service, log *slog.Logger, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := Sweep(ctx, s); err != nil && ctx.Err() == nil {
			log.Warn("housekeeping sweep failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunClaimExpiry materializes lapsed claim leases (ADR-0016 §7). Reads and
// operations never depend on it (CLAIM-050); it bounds the lag between
// effective_at and recorded_at of task.claim_expired (CLAIM-054: ≤ 30 s).
func RunClaimExpiry(ctx context.Context, s *domain.Service, log *slog.Logger, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if n, err := s.SweepClaimExpiry(ctx, 100); err != nil && ctx.Err() == nil {
			log.Warn("claim expiry sweep failed", "err", err)
		} else if n > 0 {
			log.Info("claim expiry sweep", "materialized", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func Sweep(ctx context.Context, s *domain.Service) error {
	if _, err := s.SweepPresenceExpiry(ctx, 100); err != nil {
		return err
	}
	if err := s.Storage.Update(ctx, func(tx storage.Writer) error { return tx.PruneExpired(ctx) }); err != nil {
		return err
	}
	var boards []string
	if err := s.Storage.View(ctx, func(tx storage.Reader) error {
		var err error
		boards, err = tx.BoardIDs(ctx)
		return err
	}); err != nil {
		return err
	}
	cutoff := s.Now().Add(-s.Cfg.EventRetention)
	for _, id := range boards {
		if err := s.Storage.Update(ctx, func(tx storage.Writer) error { return tx.PruneEvents(ctx, id, cutoff) }); err != nil {
			return err
		}
	}
	return nil
}
