// Package review is the reviewer's desk: claim, hold, release and decide. A reviewer only ever
// acts on their own assignments, and only a reviewer can decide.
package review

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
	"payoutreview/internal/views"
)

type Desk struct {
	Q        *db.Queries
	Reviewer lifecycle.Actor
	Now      time.Time
	// Policy loads the threshold version in force, inside this transaction, when a check runs.
	Policy   func(context.Context) (investigation.Policy, error)
	Narrator investigation.Narrator
}

func (d Desk) Queue(ctx context.Context, limit, offset int32) ([]views.Summary, error) {
	rows, err := d.Q.QueueSummaries(ctx, db.QueueSummariesParams{Limit: limit, Offset: offset})
	if err != nil {
		return nil, err
	}
	summaries := make([]views.Summary, 0, len(rows))
	for _, row := range rows {
		summaries = append(summaries, views.SummaryOf(row.WithdrawalCase, row.Recommendation, row.SarReasons))
	}
	return summaries, nil
}

func (d Desk) Assigned(ctx context.Context, limit, offset int32) ([]views.Summary, error) {
	rows, err := d.Q.ReviewerSummaries(ctx, db.ReviewerSummariesParams{
		ReviewerID: &d.Reviewer.ID, Limit: limit, Offset: offset,
	})
	if err != nil {
		return nil, err
	}
	summaries := make([]views.Summary, 0, len(rows))
	for _, row := range rows {
		summaries = append(summaries, views.SummaryOf(row.WithdrawalCase, row.Recommendation, row.SarReasons))
	}
	return summaries, nil
}

// Get shows the full investigation, but only for withdrawals assigned to this reviewer,
// including after they decide. Anything else is a 404.
func (d Desk) Get(ctx context.Context, id uuid.UUID) (views.Investigation, error) {
	withdrawal, err := views.LoadWithdrawal(ctx, d.Q, id, false)
	if err != nil {
		return views.Investigation{}, err
	}
	if !d.isMine(withdrawal) {
		return views.Investigation{}, views.NotFound(id)
	}
	return views.BuildInvestigation(ctx, d.Q, withdrawal)
}

func (d Desk) Claim(ctx context.Context, id uuid.UUID) (views.Investigation, error) {
	// The row lock makes concurrent claims queue up; the first wins, the rest see "not claimable".
	withdrawal, err := views.LoadWithdrawal(ctx, d.Q, id, true)
	if err != nil {
		return views.Investigation{}, err
	}
	if d.isMine(withdrawal) {
		return views.BuildInvestigation(ctx, d.Q, withdrawal) // A retried claim is a no-op.
	}
	if withdrawal.Status != domain.StatusQueued {
		return views.Investigation{}, domain.Conflict(domain.Problem{
			Field: "withdrawal_id", Code: "not_claimable",
			Message: fmt.Sprintf(
				"This withdrawal is %s; only queued ones can be claimed.",
				withdrawal.Status,
			),
		})
	}
	err = lifecycle.Move(ctx, d.Q, &withdrawal, lifecycle.Change{
		To: domain.StatusClaimed, ReviewerID: &d.Reviewer.ID, Action: domain.ActionClaimed,
	}, d.Reviewer, d.Now)
	if err != nil {
		return views.Investigation{}, err
	}
	return views.BuildInvestigation(ctx, d.Q, withdrawal)
}

// Hold parks a claimed withdrawal while something external is resolved. It is not a decision.
func (d Desk) Hold(ctx context.Context, id uuid.UUID, note string) (views.Investigation, error) {
	note = strings.TrimSpace(note)
	if note == "" {
		return views.Investigation{}, domain.Invalid(domain.Problem{
			Field: "note", Code: "note_required", Message: "Say what is wrong and what would release it.",
		})
	}
	withdrawal, err := d.loadMine(ctx, id, domain.StatusClaimed)
	if err != nil {
		return views.Investigation{}, err
	}
	err = lifecycle.Move(ctx, d.Q, &withdrawal, lifecycle.Change{
		To: domain.StatusOnHold, ReviewerID: withdrawal.ReviewerID, Action: domain.ActionHeld,
		Details: map[string]any{"note": note},
	}, d.Reviewer, d.Now)
	if err != nil {
		return views.Investigation{}, err
	}
	return views.BuildInvestigation(ctx, d.Q, withdrawal)
}

// Release takes a withdrawal off hold. The checks run again, so the reviewer decides on today's facts.
func (d Desk) Release(ctx context.Context, id uuid.UUID) (views.Investigation, error) {
	withdrawal, err := d.loadMine(ctx, id, domain.StatusOnHold)
	if err != nil {
		return views.Investigation{}, err
	}
	policy, err := d.Policy(ctx)
	if err != nil {
		return views.Investigation{}, err
	}
	recommendation, err := investigation.Record(ctx, d.Q, withdrawal, policy, d.Narrator)
	if err != nil {
		return views.Investigation{}, err
	}
	err = lifecycle.Move(ctx, d.Q, &withdrawal, lifecycle.Change{
		To: domain.StatusClaimed, ReviewerID: withdrawal.ReviewerID, Action: domain.ActionReleased,
		Details: recommendationDetails(recommendation),
	}, d.Reviewer, d.Now)
	if err != nil {
		return views.Investigation{}, err
	}
	return views.BuildInvestigation(ctx, d.Q, withdrawal)
}

// Reinvestigate runs the checks again now, for example after a decision was refused as stale.
func (d Desk) Reinvestigate(ctx context.Context, id uuid.UUID) (views.Investigation, error) {
	withdrawal, err := d.loadMine(ctx, id, domain.StatusClaimed)
	if err != nil {
		return views.Investigation{}, err
	}
	policy, err := d.Policy(ctx)
	if err != nil {
		return views.Investigation{}, err
	}
	recommendation, err := investigation.Record(ctx, d.Q, withdrawal, policy, d.Narrator)
	if err != nil {
		return views.Investigation{}, err
	}
	err = lifecycle.Record(ctx, d.Q, withdrawal.ID, d.Reviewer, domain.ActionReinvestigated,
		recommendationDetails(recommendation))
	if err != nil {
		return views.Investigation{}, err
	}
	return views.BuildInvestigation(ctx, d.Q, withdrawal)
}

type DecisionRequest struct {
	Outcome          domain.DecisionOutcome `json:"outcome"`
	RecommendationID int64                  `json:"recommendation_id"`
	Note             *string                `json:"note"`
	// The procedure versions on screen. Optional; when sent, a decision on procedures that have
	// changed since is refused, as with a stale recommendation.
	ProcedureVersionIDs *[]int64 `json:"procedure_version_ids"`
}

// Decide records the human's final call. Approval re-runs the checks in this transaction and
// is refused on stale evidence or past any hard stop.
func (d Desk) Decide(
	ctx context.Context,
	id uuid.UUID,
	request DecisionRequest,
) (views.Investigation, error) {
	if request.Outcome != domain.DecideApprove && request.Outcome != domain.DecideReject {
		return views.Investigation{}, domain.Invalid(domain.Problem{
			Field: "outcome", Code: "invalid_outcome", Message: "Use approve or reject. To hold, use the hold action.",
		})
	}
	withdrawal, err := d.loadMine(ctx, id, domain.StatusClaimed)
	if err != nil {
		return views.Investigation{}, err
	}
	recommendation, err := store.Optional(d.Q.LatestRecommendation(ctx, withdrawal.ID))
	if err != nil {
		return views.Investigation{}, err
	}
	if recommendation == nil || recommendation.ID != request.RecommendationID {
		return views.Investigation{}, domain.Conflict(domain.Problem{
			Field: "recommendation_id", Code: "stale_recommendation",
			Message: "A newer recommendation exists; review it before deciding.",
		})
	}

	// Hard stops and stale evidence come first: they hold whatever note the reviewer writes.
	if request.Outcome == domain.DecideApprove {
		if err := d.confirmStillApprovable(ctx, withdrawal, *recommendation); err != nil {
			return views.Investigation{}, err
		}
	}
	reviewed, err := investigation.StoredResults(*recommendation)
	if err != nil {
		return views.Investigation{}, err
	}
	shown, err := views.ShownProcedures(ctx, d.Q, reviewed)
	if err != nil {
		return views.Investigation{}, err
	}
	procedureIDs := views.ProcedureIDs(shown)
	if request.ProcedureVersionIDs != nil {
		sent := slices.Clone(*request.ProcedureVersionIDs)
		slices.Sort(sent)
		if !slices.Equal(slices.Compact(sent), procedureIDs) {
			return views.Investigation{}, domain.Conflict(domain.Problem{
				Field: "procedure_version_ids", Code: "procedures_changed",
				Message: "A procedure for this case changed since you opened it; read it again before deciding.",
			})
		}
	}
	note := trimmed(request.Note)
	overrode := string(request.Outcome) != string(recommendation.Outcome)
	if (request.Outcome == domain.DecideReject || overrode) && note == nil {
		return views.Investigation{}, domain.Invalid(domain.Problem{
			Field: "note", Code: "note_required",
			Message: "Explain a rejection, or a decision that differs from the recommendation.",
		})
	}

	// Inserted before the status changes: the database accepts a decision only on a claimed
	// withdrawal, from its assigned reviewer.
	decision, err := d.Q.InsertDecision(ctx, db.InsertDecisionParams{
		CaseID:           withdrawal.ID,
		Outcome:          request.Outcome,
		RecommendationID: recommendation.ID,
		Overrode:         overrode,
		Note:             note,
		DecidedBy:        &d.Reviewer.ID,
		DecidedAt:        d.Now,
	})
	if err != nil {
		return views.Investigation{}, fmt.Errorf("insert decision: %w", err)
	}
	for _, id := range procedureIDs {
		err := d.Q.InsertDecisionProcedure(ctx, db.InsertDecisionProcedureParams{
			DecisionID: decision.ID, ProcedureVersionID: id,
		})
		if err != nil {
			return views.Investigation{}, fmt.Errorf("record procedure %d on decision: %w", id, err)
		}
	}
	to, action := domain.StatusApproved, domain.ActionApproved
	if request.Outcome == domain.DecideReject {
		to, action = domain.StatusRejected, domain.ActionRejected
	}
	err = lifecycle.Move(ctx, d.Q, &withdrawal, lifecycle.Change{
		To: to, ReviewerID: withdrawal.ReviewerID, Action: action,
		Details: map[string]any{
			"decision_id": decision.ID, "recommendation_id": recommendation.ID, "overrode": overrode,
			"policy_version": recommendation.PolicyVersion, "procedure_version_ids": procedureIDs,
		},
	}, d.Reviewer, d.Now)
	if err != nil {
		return views.Investigation{}, err
	}
	return views.BuildInvestigation(ctx, d.Q, withdrawal)
}

// confirmStillApprovable re-runs every check, so no approval rests on stale evidence, and
// refuses approval past a hard stop whatever the reviewer believes.
func (d Desk) confirmStillApprovable(
	ctx context.Context,
	w db.WithdrawalCase,
	recommendation db.Recommendation,
) error {
	reviewed, err := investigation.StoredResults(recommendation)
	if err != nil {
		return err
	}
	// Always the version in force now: a case reviewed under one version and approved after a
	// newer one is published is re-checked under the newer one.
	policy, err := d.Policy(ctx)
	if err != nil {
		return err
	}
	current, err := investigation.Run(ctx, d.Q, w, policy)
	if err != nil {
		return err
	}
	if !investigation.SameFindings(current.Results, reviewed) {
		return domain.Conflict(domain.Problem{
			Field: "recommendation_id", Code: "evidence_changed",
			Message: "The checks give a different result now; reinvestigate and review again.",
		})
	}
	if stops := current.HardStops(); len(stops) > 0 {
		problems := make([]domain.Problem, 0, len(stops))
		for _, stop := range stops {
			problems = append(problems, domain.Problem{
				Field: "outcome", Code: "hard_stop", Message: "Cannot approve: " + stop.Message,
			})
		}
		return domain.Conflict(problems...)
	}
	return nil
}

func (d Desk) isMine(w db.WithdrawalCase) bool {
	return w.ReviewerID != nil && *w.ReviewerID == d.Reviewer.ID
}

func (d Desk) loadMine(
	ctx context.Context,
	id uuid.UUID,
	expected domain.WithdrawalStatus,
) (db.WithdrawalCase, error) {
	withdrawal, err := views.LoadWithdrawal(ctx, d.Q, id, true)
	if err != nil {
		return db.WithdrawalCase{}, err
	}
	if !d.isMine(withdrawal) {
		return db.WithdrawalCase{}, domain.Forbidden(domain.Problem{
			Field: "withdrawal_id", Code: "not_assigned", Message: "This withdrawal is not assigned to you.",
		})
	}
	if withdrawal.Status != expected {
		return db.WithdrawalCase{}, domain.Conflict(domain.Problem{
			Field: "withdrawal_id", Code: "wrong_status",
			Message: fmt.Sprintf(
				"This withdrawal is %s; this action needs it %s.",
				withdrawal.Status,
				expected,
			),
		})
	}
	return withdrawal, nil
}

func recommendationDetails(r db.Recommendation) map[string]any {
	return map[string]any{
		"recommendation_id": r.ID,
		"recommendation":    r.Outcome,
		"policy_version":    r.PolicyVersion,
	}
}

func trimmed(note *string) *string {
	if note == nil || strings.TrimSpace(*note) == "" {
		return nil
	}
	value := strings.TrimSpace(*note)
	return &value
}
