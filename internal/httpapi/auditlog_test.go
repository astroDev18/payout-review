package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"payoutreview/internal/auditlog"
	"payoutreview/internal/testkit"
)

func problemsContain(report auditlog.Report, fragment string) bool {
	for _, p := range report.Problems {
		if strings.Contains(p, fragment) {
			return true
		}
	}
	return false
}

// The audit history streams, hash-chained, to write-once storage; the verifier finds any edit,
// deletion, late commit or restore gap, even one made as a database superuser.
func TestTheAuditHistoryStreamsToWriteOnceStorage(t *testing.T) {
	env := testkit.New(t)
	ctx := context.Background()
	sink := auditlog.FileSink{Dir: t.TempDir()}
	held(env, "c1")
	held(env, "c2")
	later := time.Now().Add(2 * auditlog.Lag)
	out, err := auditlog.Export(ctx, env.AppPool, sink, later)
	if err != nil || out.Events == 0 {
		t.Fatalf("export: %+v %v", out, err)
	}
	if again, _ := auditlog.Export(ctx, env.AppPool, sink, later); again.Events != 0 {
		t.Fatal("the same events exported twice")
	}
	report, err := auditlog.Verify(ctx, env.AppPool, sink)
	if err != nil || len(report.Problems) != 0 || report.Events != out.Events {
		t.Fatalf("a clean history: %+v %v", report, err)
	}
	if err := sink.Write(ctx, out.Segment, []byte("rewritten\n")); !errors.Is(err, auditlog.ErrExists) {
		t.Fatalf("storage let a segment be replaced: %v", err)
	}

	// A superuser edits an event, deletes another (as a restore from an older backup would lose
	// it), and an event commits late with an ID below the checkpoint.
	env.Exec(`ALTER TABLE audit_events DISABLE TRIGGER USER`)
	ids := []int64{}
	rows, _ := env.Pool.Query(ctx, `SELECT id FROM audit_events ORDER BY id LIMIT 2`)
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	env.Exec(`UPDATE audit_events SET details = '{"note":"nothing to see"}' WHERE id = $1`, ids[0])
	env.Exec(`DELETE FROM audit_events WHERE id = $1`, ids[1])
	env.Exec(`ALTER TABLE audit_events ENABLE TRIGGER USER`)
	report, _ = auditlog.Verify(ctx, env.AppPool, sink)
	if !problemsContain(report, "differs from its exported copy") || !problemsContain(report, "missing from the database") {
		t.Fatalf("tampering not found: %v", report.Problems)
	}

	// Someone with the storage's file access edits a stored segment.
	path := filepath.Join(sink.Dir, out.Segment)
	_ = os.Chmod(path, 0o644)
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), `\"action\": \"`, `\"action\": \"x`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	report, _ = auditlog.Verify(ctx, env.AppPool, sink)
	if !problemsContain(report, "chain breaks") {
		t.Fatalf("an edited segment not found: %v", report.Problems)
	}
}

// An event that commits after its ID was passed by the export is reported, never silently lost.
func TestALateCommittedAuditEventIsReported(t *testing.T) {
	env := testkit.New(t)
	ctx := context.Background()
	sink := auditlog.FileSink{Dir: t.TempDir()}
	id := held(env, "c1")
	if _, err := auditlog.Export(ctx, env.AppPool, sink, time.Now().Add(2*auditlog.Lag)); err != nil {
		t.Fatal(err)
	}
	var low int64
	_ = env.Pool.QueryRow(ctx, `SELECT min(id) - 1 FROM audit_events`).Scan(&low)
	env.Exec(`INSERT INTO audit_events (id, case_id, actor_id, action, trace_id, details, occurred_at)
		VALUES ($1, $2, 'reviewer-1', 'claimed', gen_random_uuid(), '{}', $3)`, low, id, env.Clock.Now().Add(-time.Hour))
	report, _ := auditlog.Verify(ctx, env.AppPool, sink)
	if !problemsContain(report, "never exported") {
		t.Fatalf("a late event not reported: %v", report.Problems)
	}
}

// Ops and compliance can take a copy of the audit history, a page at a time; reviewers can't.
func TestTheAuditHistoryCanBeExported(t *testing.T) {
	env := testkit.New(t)
	env.Approved(env.CleanCustomer("c1"), 20000)
	r := env.Call(testkit.OpsAdmin, http.MethodGet, "/ops/audit/export", nil)
	lines := strings.Split(strings.TrimSpace(string(r.Body)), "\n")
	if r.Status != http.StatusOK || len(lines) < 2 || !json.Valid([]byte(lines[0])) {
		t.Fatalf("export: %d, %d lines: %.200s", r.Status, len(lines), r.Body)
	}
	if r := env.Call(testkit.Reviewer, http.MethodGet, "/ops/audit/export", nil); r.Status != http.StatusForbidden {
		t.Fatalf("a reviewer exported the audit history: %d", r.Status)
	}
	if r := env.Call(testkit.OpsAdmin, http.MethodGet, "/ops/audit/checkpoints", nil); r.Status != http.StatusOK {
		t.Fatalf("checkpoints: %d", r.Status)
	}
}
