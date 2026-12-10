package dbfiles_test

import (
	"context"
	"database/sql"
	"os"
	"strconv"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	dbfiles "payoutreview/db"
)

func serverURL() string {
	if url := os.Getenv("TEST_DATABASE_URL"); url != "" {
		return url
	}
	return "postgres://127.0.0.1:5432"
}

func open(t *testing.T, name string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("pgx", strings.TrimRight(serverURL(), "/")+"/"+name+"?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func exec(t *testing.T, conn *sql.DB, statement string) {
	t.Helper()
	if _, err := conn.Exec(statement); err != nil {
		t.Fatalf("%v\n%s", err, statement)
	}
}

// Withdrawals made under the old schema (status on the withdrawal) become cases with the same
// ID, status, reviewer and history, and none is lost or doubled.
func TestTheCaseMigrationKeepsEveryWithdrawalAndItsHistory(t *testing.T) {
	ctx := context.Background()
	admin := open(t, "postgres")
	defer admin.Close()
	const name = "migrate_cases_test"
	exec(t, admin, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	exec(t, admin, `CREATE DATABASE `+name)
	defer exec(t, admin, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)

	conn := open(t, name)
	defer conn.Close()
	goose.SetBaseFS(dbfiles.Migrations)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpToContext(ctx, conn, "migrations", 2); err != nil {
		t.Fatal(err)
	}

	// Through the old guards: one queued, one claimed, one approved with a decision.
	exec(t, conn, `
		INSERT INTO users (id, role) VALUES ('platform-wallet', 'platform'), ('reviewer-1', 'reviewer');
		INSERT INTO customers VALUES ('c1', 'Ada Lovelace', 'verified', 'active', 0, now());
		INSERT INTO payment_methods VALUES ('c1-card', 'c1', 'card', 'Ada Lovelace', 'individual', 'fp', true, now());`)
	for _, w := range []struct{ id, to string }{
		{"00000000-0000-0000-0000-000000000001", "queued"},
		{"00000000-0000-0000-0000-000000000002", "claimed"},
		{"00000000-0000-0000-0000-000000000003", "approved"},
	} {
		script := `BEGIN;
			INSERT INTO withdrawals (id, external_reference, customer_id, payout_method_id, amount_cents, currency, status, created_by, requested_at, customer_requested_at, status_changed_at)
			VALUES ('` + w.id + `', 'ref-` + w.id[35:] + `', 'c1', 'c1-card', 100, 'USD', 'received', 'platform-wallet', now(), now(), now());
			INSERT INTO recommendations (withdrawal_id, outcome, policy_version, checks, sar_reasons, created_by)
			VALUES ('` + w.id + `', 'approve', 'v1', '[]', '{}', 'platform-wallet');
			INSERT INTO audit_events (withdrawal_id, actor_id, action, trace_id, details)
			VALUES ('` + w.id + `', 'platform-wallet', 'received', gen_random_uuid(), '{}');
			UPDATE withdrawals SET status = 'queued' WHERE id = '` + w.id + `';`
		if w.to != "queued" {
			script += `UPDATE withdrawals SET status = 'claimed', reviewer_id = 'reviewer-1' WHERE id = '` + w.id + `';`
		}
		if w.to == "approved" {
			script += `INSERT INTO decisions (withdrawal_id, outcome, recommendation_id, overrode, decided_by, decided_at)
				SELECT '` + w.id + `', 'approve', id, false, 'reviewer-1', now() FROM recommendations WHERE withdrawal_id = '` + w.id + `';
				UPDATE withdrawals SET status = 'approved' WHERE id = '` + w.id + `';`
		}
		exec(t, conn, script+`COMMIT;`)
	}

	if err := goose.UpContext(ctx, conn, "migrations"); err != nil {
		t.Fatal(err)
	}

	rows, err := conn.Query(`SELECT c.id, c.case_type, c.status, coalesce(c.assignee_id, ''),
		(SELECT count(*) FROM audit_events a WHERE a.case_id = c.id),
		(SELECT count(*) FROM decisions d WHERE d.case_id = c.id)
		FROM cases c ORDER BY c.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := []string{
		"00000000-0000-0000-0000-000000000001 withdrawal queued  1 0",
		"00000000-0000-0000-0000-000000000002 withdrawal claimed reviewer-1 1 0",
		"00000000-0000-0000-0000-000000000003 withdrawal approved reviewer-1 1 1",
	}
	var got []string
	for rows.Next() {
		var id, caseType, status, assignee string
		var events, decisions int
		if err := rows.Scan(&id, &caseType, &status, &assignee, &events, &decisions); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{id, caseType, status, assignee, strconv.Itoa(events), strconv.Itoa(decisions)}, " "))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("after migrating:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var viewed int
	if err := conn.QueryRow(`SELECT count(*) FROM withdrawal_cases`).Scan(&viewed); err != nil || viewed != 3 {
		t.Fatalf("withdrawal_cases shows %d rows (err %v), want 3", viewed, err)
	}
}
