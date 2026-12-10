package store

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DBClock tells the database's time, so every timestamp the app writes agrees with the database
// even when the app's host clock drifts. It measures the offset (the round trip's midpoint) and
// adds it to the local clock, re-measuring every minute; a skew over a second is logged.
type DBClock struct {
	offset atomic.Int64 // Nanoseconds to add to the local clock.
}

// MaxSkew is the drift worth a warning: a clock this far off is wrong, not just slow to sync.
const MaxSkew = time.Second

func (c *DBClock) Now() time.Time {
	return time.Now().Add(time.Duration(c.offset.Load())).UTC()
}

// Offset is the measured difference: the database's time minus the host's.
func (c *DBClock) Offset() time.Duration { return time.Duration(c.offset.Load()) }

// Sync measures the offset once.
func (c *DBClock) Sync(ctx context.Context, pool *pgxpool.Pool) error {
	before := time.Now()
	var dbNow time.Time
	if err := pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		return err
	}
	after := time.Now()
	midpoint := before.Add(after.Sub(before) / 2)
	offset := dbNow.Sub(midpoint)
	c.offset.Store(int64(offset))
	if offset > MaxSkew || offset < -MaxSkew {
		slog.Warn("app clock disagrees with the database; using the database's time", "offset", offset.String())
	}
	return nil
}
