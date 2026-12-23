package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/recurso-dev/recurso/internal/core/port"
)

// runWithWorkerLock guards a periodic worker sweep with a distributed lock so
// multi-instance deployments run daily sweeps on at most one instance at a time.
// A nil locker runs fn directly (preserving unit-test / single-instance setups).
// On a lock-store error it skips the sweep (fail closed) rather than risking
// concurrent duplicate runs (e.g. rotating OAuth refresh tokens).
func runWithWorkerLock(ctx context.Context, locker port.Locker, key string, ttl time.Duration, fn func(context.Context)) {
	if locker == nil {
		fn(ctx)
		return
	}
	release, ok, err := locker.Obtain(ctx, key, ttl)
	if err != nil {
		slog.ErrorContext(ctx, "worker lock acquisition failed; skipping sweep", "lock_key", key, "error", err)
		return
	}
	if !ok {
		slog.DebugContext(ctx, "skipping worker sweep; lock held by another instance", "lock_key", key)
		return
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := release(rctx); err != nil {
			slog.Warn("failed to release worker lock", "lock_key", key, "error", err)
		}
	}()
	fn(ctx)
}
