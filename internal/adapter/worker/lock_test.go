package worker

import (
	"context"
	"errors"
	"testing"
	"time"
)

type stubLocker struct {
	ok       bool
	err      error
	gotKey   string
	released bool
}

func (l *stubLocker) Obtain(_ context.Context, key string, _ time.Duration) (func(context.Context) error, bool, error) {
	l.gotKey = key
	if l.err != nil {
		return nil, false, l.err
	}
	if !l.ok {
		return nil, false, nil
	}
	return func(context.Context) error {
		l.released = true
		return nil
	}, true, nil
}

func TestRunWithWorkerLock(t *testing.T) {
	t.Run("nil locker runs directly", func(t *testing.T) {
		ran := false
		runWithWorkerLock(context.Background(), nil, "k", time.Minute, func(context.Context) { ran = true })
		if !ran {
			t.Fatal("expected fn to run when locker is nil")
		}
	})

	t.Run("acquired lock runs and releases", func(t *testing.T) {
		l := &stubLocker{ok: true}
		ran := false
		runWithWorkerLock(context.Background(), l, "worker:test", time.Minute, func(context.Context) { ran = true })
		if !ran {
			t.Fatal("expected fn to run when lock acquired")
		}
		if !l.released {
			t.Fatal("expected lock to be released")
		}
		if l.gotKey != "worker:test" {
			t.Fatalf("got lock key %q, want worker:test", l.gotKey)
		}
	})

	t.Run("unacquired lock skips sweep", func(t *testing.T) {
		l := &stubLocker{ok: false}
		ran := false
		runWithWorkerLock(context.Background(), l, "worker:test", time.Minute, func(context.Context) { ran = true })
		if ran {
			t.Fatal("expected fn to be skipped when lock is held by another instance")
		}
	})

	t.Run("lock error fails closed", func(t *testing.T) {
		l := &stubLocker{err: errors.New("redis down")}
		ran := false
		runWithWorkerLock(context.Background(), l, "worker:test", time.Minute, func(context.Context) { ran = true })
		if ran {
			t.Fatal("expected fn to be skipped on lock error")
		}
	})
}
