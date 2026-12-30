package db

import "testing"

func TestPoolSizesFromEnv(t *testing.T) {
	t.Run("defaults when unset", func(t *testing.T) {
		t.Setenv("DB_MAX_OPEN_CONNS", "")
		t.Setenv("DB_MAX_IDLE_CONNS", "")
		maxOpen, maxIdle := poolSizesFromEnv()
		if maxOpen != defaultMaxOpenConns || maxIdle != defaultMaxIdleConns {
			t.Fatalf("got (%d, %d), want (%d, %d)", maxOpen, maxIdle, defaultMaxOpenConns, defaultMaxIdleConns)
		}
	})

	t.Run("uses valid overrides", func(t *testing.T) {
		t.Setenv("DB_MAX_OPEN_CONNS", "8")
		t.Setenv("DB_MAX_IDLE_CONNS", "2")
		maxOpen, maxIdle := poolSizesFromEnv()
		if maxOpen != 8 || maxIdle != 2 {
			t.Fatalf("got (%d, %d), want (8, 2)", maxOpen, maxIdle)
		}
	})

	t.Run("clamps idle to max open", func(t *testing.T) {
		t.Setenv("DB_MAX_OPEN_CONNS", "4")
		t.Setenv("DB_MAX_IDLE_CONNS", "10")
		maxOpen, maxIdle := poolSizesFromEnv()
		if maxOpen != 4 || maxIdle != 4 {
			t.Fatalf("got (%d, %d), want (4, 4)", maxOpen, maxIdle)
		}
	})

	t.Run("falls back on invalid or non-positive values", func(t *testing.T) {
		t.Setenv("DB_MAX_OPEN_CONNS", "0")
		t.Setenv("DB_MAX_IDLE_CONNS", "abc")
		maxOpen, maxIdle := poolSizesFromEnv()
		if maxOpen != defaultMaxOpenConns || maxIdle != defaultMaxIdleConns {
			t.Fatalf("got (%d, %d), want (%d, %d)", maxOpen, maxIdle, defaultMaxOpenConns, defaultMaxIdleConns)
		}
	})
}
