package db

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"strconv"
	"time"

	_ "github.com/lib/pq"
)

// defaultSlowQueryThreshold is used when SLOW_QUERY_THRESHOLD_MS is unset.
const (
	defaultSlowQueryThreshold = 250 * time.Millisecond
	defaultMaxOpenConns       = 25
	defaultMaxIdleConns       = 5
)

// NewConnection establishes a connection pool to Postgres. Statements slower
// than SLOW_QUERY_THRESHOLD_MS (default 250; 0 disables) are logged at WARN
// with the statement text — see slowlog.go. Pool sizes default to 25 open /
// 5 idle and can be tuned via DB_MAX_OPEN_CONNS / DB_MAX_IDLE_CONNS (e.g. for
// managed poolers like Supabase Session Pooler).
func NewConnection(dbURL string) (*sql.DB, error) {
	return NewConnectionWithSlowLog(dbURL, slowQueryThresholdFromEnv(), nil)
}

// NewConnectionWithSlowLog is NewConnection with an explicit slow-query
// threshold and logger (nil = slog.Default()).
func NewConnectionWithSlowLog(dbURL string, threshold time.Duration, logger *slog.Logger) (*sql.DB, error) {
	connector, err := newSlowLogConnector(dbURL, threshold, logger)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector)

	pingCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, err
	}

	// Pool settings (configurable for constrained managed poolers like Supabase).
	maxOpen, maxIdle := poolSizesFromEnv()
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(5 * time.Minute)

	return db, nil
}

func poolSizesFromEnv() (maxOpen, maxIdle int) {
	maxOpen = positiveIntEnv("DB_MAX_OPEN_CONNS", defaultMaxOpenConns)
	maxIdle = positiveIntEnv("DB_MAX_IDLE_CONNS", defaultMaxIdleConns)
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	return maxOpen, maxIdle
}

func positiveIntEnv(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		slog.Warn("invalid "+key+", using default", "value", v, "default", fallback)
		return fallback
	}
	return n
}

func slowQueryThresholdFromEnv() time.Duration {
	v := os.Getenv("SLOW_QUERY_THRESHOLD_MS")
	if v == "" {
		return defaultSlowQueryThreshold
	}
	ms, err := strconv.Atoi(v)
	if err != nil || ms < 0 {
		slog.Warn("invalid SLOW_QUERY_THRESHOLD_MS, using default", "value", v, "default_ms", defaultSlowQueryThreshold.Milliseconds())
		return defaultSlowQueryThreshold
	}
	return time.Duration(ms) * time.Millisecond
}
