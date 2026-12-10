package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// Actor is the agent: every step it takes is audited under this ID.
var Actor = lifecycle.Actor{ID: domain.ActorAgent}

// Deadline is the most a case waits on the model. Nothing waits on the agent: the case is usable
// throughout, and past this the template summary shows.
const Deadline = 30 * time.Second

// Runner runs the agent on cases.
type Runner struct {
	Pool  *pgxpool.Pool
	Model Model // Nil: no model configured; every run shows the template summary.
	// Monthly spend cap per deployment, in micro-dollars. Zero means no model calls at all.
	BudgetMicroUSD int64
	Now            func() time.Time
	Deadline       time.Duration // Deadline when zero.
	kick           chan struct{}
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

// NewRunner builds a runner ready to loop and be nudged.
func NewRunner(pool *pgxpool.Pool, model Model, budgetMicroUSD int64) *Runner {
	return &Runner{Pool: pool, Model: model, BudgetMicroUSD: budgetMicroUSD, kick: make(chan struct{}, 1)}
}

// Kick nudges the loop to run pending cases now. Safe on a nil runner.
func (r *Runner) Kick() {
	if r == nil || r.kick == nil {
		return
	}
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// ModelName is the configured model, or "none".
func (r *Runner) ModelName() string {
	if r == nil || r.Model == nil {
		return "none"
	}
	return r.Model.Name()
}

// Outcome is what one run did.
type Outcome struct {
	RunID     int64  `json:"run_id"`
	State     string `json:"state"` // done, fallback, cached, discarded, skipped
	Reason    string `json:"reason,omitempty"`
	Dropped   int    `json:"dropped"`
	CostMicro int64  `json:"cost_microusd"`
}

// MonthStart is the first moment of the month a run counts against.
func MonthStart(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Run runs the agent once on a case. Its read-only steps and the start of the run commit first;
// the model is asked outside any transaction, within the deadline; the answer is checked and
// recorded in a second transaction. The same evidence twice reuses the earlier suggestion.
func (r *Runner) Run(ctx context.Context, caseID uuid.UUID, requestedBy string) (Outcome, error) {
	var pkg *Package
	var run *db.AgentRun
	var out Outcome
	var spent int64
	started := r.now()
	err := store.InTx(ctx, r.Pool, func(q *db.Queries) error {
		var err error
		if pkg, err = Gather(ctx, q, caseID, started); err != nil || pkg == nil {
			return err
		}
		hash := pkg.Hash()
		cached, err := store.Optional(q.DoneAgentRunForEvidence(ctx, db.DoneAgentRunForEvidenceParams{CaseID: caseID, EvidenceHash: hash}))
		if err != nil {
			return err
		}
		if cached != nil {
			out = Outcome{RunID: cached.ID, State: "cached"}
			return nil
		}
		run, err = store.Optional(q.StartAgentRun(ctx, db.StartAgentRunParams{CaseID: caseID, EvidenceHash: hash, RequestedBy: requestedBy, StartedAt: started}))
		if err != nil {
			return err
		}
		if run == nil {
			// Another run is already going on this case: it wins, this one is discarded.
			out = Outcome{State: "discarded"}
			if err := q.InsertDiscardedAgentRun(ctx, db.InsertDiscardedAgentRunParams{CaseID: caseID, EvidenceHash: hash, RequestedBy: requestedBy, StartedAt: started}); err != nil {
				return err
			}
			return lifecycle.Record(ctx, q, caseID, Actor, domain.ActionAgentRunDiscarded, map[string]any{"requested_by": requestedBy, "evidence_hash": hash})
		}
		for _, step := range pkg.Steps {
			// Each read-only step: the tool, its input, a summary of its output, and the model
			// (none: these steps are code, not the model).
			err := lifecycle.Record(ctx, q, caseID, Actor, domain.ActionAgentStep, map[string]any{
				"run_id": run.ID, "tool": step.Tool, "input": step.Input, "output_summary": step.Summary, "model": "none (read-only step)",
			})
			if err != nil {
				return err
			}
		}
		spent, err = q.AgentSpendSince(ctx, MonthStart(started))
		return err
	})
	if err != nil || pkg == nil || run == nil {
		if pkg == nil && err == nil {
			out.State = "skipped"
		}
		return out, err
	}

	draft, usage, reason := r.ask(ctx, pkg, spent)
	checked, dropped := Checked(draft, pkg)
	state, summary, template := "done", checked.Summary, false
	if reason != "" {
		state, summary, template, checked, dropped = "fallback", pkg.Template, true, Draft{Claims: []Claim{}}, nil
	} else if summary == "" {
		summary, template = pkg.Template, true // No supported claim: the template stands in.
	}
	out = Outcome{RunID: run.ID, State: state, Reason: reason, Dropped: len(dropped), CostMicro: usage.CostMicroUSD()}
	err = store.InTx(ctx, r.Pool, func(q *db.Queries) error {
		claims, _ := json.Marshal(checked.Claims)
		droppedRaw, _ := json.Marshal(orEmpty(dropped))
		var proposal []byte
		if checked.Proposal != nil {
			proposal, _ = json.Marshal(checked.Proposal)
		}
		var model, reasonPtr, reply *string
		if usage.Model != "" {
			model = &usage.Model
		}
		if reason != "" {
			reasonPtr = &reason
		}
		if checked.Reply != "" {
			reply = &checked.Reply
		}
		rows, err := q.FinishAgentRun(ctx, db.FinishAgentRunParams{
			ID: run.ID, State: state, Reason: reasonPtr, FinishedAt: pgtype.Timestamptz{Time: r.now(), Valid: true}, Model: model,
			InputTokens: int32(usage.InputTokens), OutputTokens: int32(usage.OutputTokens), CostMicrousd: out.CostMicro,
			Summary: &summary, Template: template, ReplyDraft: reply, Claims: claims, Proposal: proposal, Dropped: droppedRaw,
		})
		if err != nil || rows == 0 {
			return err // Settled meanwhile: that result stands.
		}
		for _, d := range dropped {
			action := domain.ActionAgentClaimDropped
			if d.Kind == "proposal" {
				action = domain.ActionAgentProposalDropped
			}
			slog.Warn("agent output dropped", "case_id", caseID, "run_id", run.ID, "kind", d.Kind, "reason", d.Reason)
			if err := lifecycle.Record(ctx, q, caseID, Actor, action, map[string]any{"run_id": run.ID, "text": d.Text, "reason": d.Reason, "detail": d.Detail}); err != nil {
				return err
			}
		}
		if state == "fallback" {
			return lifecycle.Record(ctx, q, caseID, Actor, domain.ActionAgentFallback, map[string]any{"run_id": run.ID, "reason": reason, "model": usage.Model})
		}
		var action *string
		if checked.Proposal != nil {
			action = &checked.Proposal.Action
		}
		return lifecycle.Record(ctx, q, caseID, Actor, domain.ActionAgentSuggested, map[string]any{
			"run_id": run.ID, "model": usage.Model, "claims": len(checked.Claims), "dropped": len(dropped), "proposal": action,
			"input_tokens": usage.InputTokens, "output_tokens": usage.OutputTokens, "cost_microusd": out.CostMicro, "evidence_hash": pkg.Hash(),
		})
	})
	return out, err
}

// ask calls the model within the deadline and the budget. A reason means no usable answer:
// the template shows. A malformed answer is not retried: the next run is a person's re-run or
// new evidence.
func (r *Runner) ask(ctx context.Context, pkg *Package, spent int64) (Draft, Usage, string) {
	switch {
	case r.Model == nil:
		return Draft{}, Usage{}, "no_model"
	case r.BudgetMicroUSD <= 0 || spent >= r.BudgetMicroUSD:
		return Draft{}, Usage{Model: r.Model.Name()}, "over_budget"
	}
	deadline := r.Deadline
	if deadline == 0 {
		deadline = Deadline
	}
	call, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	draft, usage, err := r.Model.Draft(call, pkg)
	if usage.Model == "" {
		usage.Model = r.Model.Name()
	}
	switch {
	case err == nil:
		return draft, usage, ""
	case errors.Is(err, context.DeadlineExceeded) || call.Err() != nil:
		return Draft{}, usage, "timeout"
	case errors.Is(err, ErrMalformed):
		return Draft{}, usage, "malformed"
	case errors.Is(err, ErrRefused):
		return Draft{}, usage, "refused"
	default:
		slog.Warn("agent model unavailable", "error", err)
		return Draft{}, usage, "unavailable"
	}
}

// RunPending runs the agent on up to limit cases not yet run on: held or flagged withdrawals,
// open alerts, open trade reviews.
func (r *Runner) RunPending(ctx context.Context, limit int32) (int, error) {
	var candidates []db.Case
	err := store.InTx(ctx, r.Pool, func(q *db.Queries) error {
		var err error
		candidates, err = q.AgentCandidates(ctx, limit)
		return err
	})
	if err != nil {
		return 0, err
	}
	for _, c := range candidates {
		if _, err := r.Run(ctx, c.ID, domain.ActorAgent); err != nil {
			return 0, err
		}
	}
	return len(candidates), nil
}

func orEmpty(list []Dropped) []Dropped {
	if list == nil {
		return []Dropped{}
	}
	return list
}

// Kicked is the channel a nudge arrives on, for the worker group.
func (r *Runner) Kicked() <-chan struct{} {
	if r == nil {
		return nil
	}
	return r.kick
}
