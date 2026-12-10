// Package store wraps the pgx pool: transactions, and the "no row is not an error" case.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
)

// NewPool connects to PostgreSQL. Timestamps always come back in UTC, so API responses and
// audit records never depend on the server's local time zone.
func NewPool(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{
			Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
		})
		return nil
	}
	return pgxpool.NewWithConfig(ctx, config)
}

// InTx runs fn in one transaction. It commits if fn returns nil and rolls back otherwise, so a
// change and its audit event can never be stored apart.
func InTx(ctx context.Context, pool *pgxpool.Pool, fn func(q *db.Queries) error) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return fn(db.New(tx))
	})
}

// InReadOnlyTx runs fn in a READ ONLY transaction: PostgreSQL itself refuses any write, which
// is how shadow mode proves it never changes anything.
func InReadOnlyTx(ctx context.Context, pool *pgxpool.Pool, fn func(q *db.Queries) error) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return fn(db.New(tx))
	})
}

// InSnapshotTx is read-only and sees one snapshot throughout, for reads that span many queries.
func InSnapshotTx(ctx context.Context, pool *pgxpool.Pool, fn func(q *db.Queries) error) error {
	options := pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}
	return pgx.BeginTxFunc(ctx, pool, options, func(tx pgx.Tx) error {
		return fn(db.New(tx))
	})
}

// Optional turns "no rows" into nil, and passes every other error through.
func Optional[T any](value T, err error) (*T, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &value, nil
}
