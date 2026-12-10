package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"payoutreview/internal/store"
	"payoutreview/internal/testkit"
)

// The app's database role has no UPDATE, DELETE or TRUNCATE right on any history table: the
// privilege itself is missing, before any trigger would refuse. The history tables are every
// table guarded by reject_history_change, so a new one is covered the day it's added.
func TestTheAppRoleCannotRewriteHistory(t *testing.T) {
	env := testkit.New(t)
	ctx := context.Background()
	rows, err := env.Pool.Query(ctx, `
		SELECT DISTINCT c.relname, a.attname
		FROM pg_trigger tg
		JOIN pg_proc p ON p.oid = tg.tgfoid AND p.proname = 'reject_history_change'
		JOIN pg_class c ON c.oid = tg.tgrelid
		JOIN pg_index i ON i.indrelid = c.oid AND i.indisprimary
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = i.indkey[0]
		WHERE NOT tg.tgisinternal
		ORDER BY c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	type table struct{ name, key string }
	var tables []table
	for rows.Next() {
		var tb table
		if err := rows.Scan(&tb.name, &tb.key); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, tb)
	}
	rows.Close()
	if len(tables) < 20 {
		t.Fatalf("found only %d history tables; the query is wrong", len(tables))
	}
	for _, tb := range tables {
		for _, statement := range []string{
			fmt.Sprintf(`UPDATE %q SET %q = %q WHERE false`, tb.name, tb.key, tb.key),
			fmt.Sprintf(`DELETE FROM %q WHERE false`, tb.name),
			fmt.Sprintf(`TRUNCATE %q`, tb.name),
		} {
			_, err := env.AppPool.Exec(ctx, statement)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
				t.Errorf("the app role ran %q: %v", statement, err)
			}
		}
	}
	t.Logf("%d history tables checked", len(tables))
}

// Every time the app writes comes from the database: the clock measures the database's time.
func TestTheClockTellsTheDatabasesTime(t *testing.T) {
	env := testkit.New(t)
	var clock store.DBClock
	if err := clock.Sync(context.Background(), env.AppPool); err != nil {
		t.Fatal(err)
	}
	var dbNow time.Time
	_ = env.Pool.QueryRow(context.Background(), `SELECT clock_timestamp()`).Scan(&dbNow)
	if gap := clock.Now().Sub(dbNow); gap > time.Second || gap < -time.Second {
		t.Fatalf("the clock is %s from the database's", gap)
	}
}
