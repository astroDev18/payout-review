// Package ops keeps the queue moving. Ops admins see everything and can reassign open work,
// but they never decide and never touch a decided withdrawal.
package ops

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

type Console struct {
	Q      *db.Queries
	Admin  lifecycle.Actor
	Now    time.Time
	Policy func(context.Context) (investigation.Policy, error) // The version in force, loaded on use.
}

func (c Console) Search(
	ctx context.Context,
	status *domain.WithdrawalStatus,
	limit, offset int32,
) ([]views.Summary, error) {
	var filter *string
	if status != nil {
		value := string(*status)
		filter = &value
	}
	rows, err := c.Q.AllSummaries(ctx, db.AllSummariesParams{Status: filter, Limit: limit, Offset: offset})
	if err != nil {
		return nil, err
	}
	summaries := make([]views.Summary, 0, len(rows))
	for _, row := range rows {
		summaries = append(summaries, views.SummaryOf(row.WithdrawalCase, row.Recommendation, row.SarReasons))
	}
	return summaries, nil
}

func (c Console) Get(ctx context.Context, id uuid.UUID) (views.Investigation, error) {
	withdrawal, err := views.LoadWithdrawal(ctx, c.Q, id, false)
	if err != nil {
		return views.Investigation{}, err
	}
	return views.BuildInvestigation(ctx, c.Q, withdrawal)
}

// Assign gives a queued withdrawal to a reviewer, or moves a claimed or held one to another.
func (c Console) Assign(ctx context.Context, id uuid.UUID, reviewerID string) (views.Investigation, error) {
	reviewerID = strings.TrimSpace(reviewerID)
	reviewer, err := store.Optional(c.Q.GetUser(ctx, reviewerID))
	if err != nil {
		return views.Investigation{}, err
	}
	if reviewer == nil || reviewer.Role != domain.RoleReviewer {
		return views.Investigation{}, domain.Invalid(domain.Problem{
			Field: "reviewer_id", Code: "not_a_reviewer", Message: reviewerID + " is not a reviewer.",
		})
	}
	withdrawal, err := views.LoadWithdrawal(ctx, c.Q, id, true)
	if err != nil {
		return views.Investigation{}, err
	}
	previous := withdrawal.ReviewerID
	if previous != nil && *previous == reviewerID {
		return views.BuildInvestigation(ctx, c.Q, withdrawal) // Already theirs: a no-op.
	}

	switch withdrawal.Status {
	case domain.StatusQueued:
		err = lifecycle.Move(ctx, c.Q, &withdrawal, lifecycle.Change{
			To: domain.StatusClaimed, ReviewerID: &reviewerID, Action: domain.ActionAssigned,
			Details: map[string]any{"reviewer_id": reviewerID},
		}, c.Admin, c.Now)
	case domain.StatusClaimed, domain.StatusOnHold:
		if err = c.Q.ReassignCase(ctx, db.ReassignCaseParams{ID: withdrawal.ID, AssigneeID: &reviewerID}); err != nil {
			return views.Investigation{}, err
		}
		withdrawal.ReviewerID = &reviewerID
		err = lifecycle.Record(ctx, c.Q, withdrawal.ID, c.Admin, domain.ActionReassigned,
			map[string]any{"from": previous, "to": reviewerID})
	default:
		return views.Investigation{}, domain.Conflict(domain.Problem{
			Field: "withdrawal_id", Code: "not_reassignable",
			Message: fmt.Sprintf("A %s withdrawal can't be reassigned.", withdrawal.Status),
		})
	}
	if err != nil {
		return views.Investigation{}, err
	}
	return views.BuildInvestigation(ctx, c.Q, withdrawal)
}

type ReviewerLoad struct {
	ReviewerID  string `json:"reviewer_id"`
	Claimed     int    `json:"claimed"`
	OnHold      int    `json:"on_hold"`
	StaleClaims int    `json:"stale_claims"` // Claimed longer than the policy's ClaimStaleAfter.
}

type Workload struct {
	Unclaimed        int            `json:"unclaimed"`
	OverdueUnclaimed int            `json:"overdue_unclaimed"` // Queued longer than QueueOverdueAfter.
	Reviewers        []ReviewerLoad `json:"reviewers"`
}

func (c Console) Workload(ctx context.Context) (Workload, error) {
	queuedSince, err := c.Q.QueuedSince(ctx)
	if err != nil {
		return Workload{}, err
	}
	policy, err := c.Policy(ctx)
	if err != nil {
		return Workload{}, err
	}
	workload := Workload{Unclaimed: len(queuedSince), Reviewers: []ReviewerLoad{}}
	overdueBefore := c.Now.Add(-policy.QueueOverdueAfter)
	for _, since := range queuedSince {
		if since.Before(overdueBefore) {
			workload.OverdueUnclaimed++
		}
	}

	assignments, err := c.Q.OpenAssignments(ctx)
	if err != nil {
		return Workload{}, err
	}
	staleBefore := c.Now.Add(-policy.ClaimStaleAfter)
	loads := map[string]*ReviewerLoad{}
	for _, assignment := range assignments {
		reviewerID := *assignment.ReviewerID // Never null for claimed or held: a database CHECK.
		load, seen := loads[reviewerID]
		if !seen {
			load = &ReviewerLoad{ReviewerID: reviewerID}
			loads[reviewerID] = load
		}
		if assignment.Status == domain.StatusOnHold {
			load.OnHold++
			continue
		}
		load.Claimed++
		if assignment.StatusChangedAt.Before(staleBefore) {
			load.StaleClaims++
		}
	}
	for _, load := range loads {
		workload.Reviewers = append(workload.Reviewers, *load)
	}
	slices.SortFunc(
		workload.Reviewers,
		func(a, b ReviewerLoad) int { return strings.Compare(a.ReviewerID, b.ReviewerID) },
	)
	return workload, nil
}

type Finding struct {
	WithdrawalID      uuid.UUID               `json:"withdrawal_id"`
	Kind              domain.FindingKind      `json:"kind"`
	StatusAtDetection domain.WithdrawalStatus `json:"status_at_detection"`
	Message           string                  `json:"message"`
	DetectedAt        time.Time               `json:"detected_at"`
}

type Reconciliation struct {
	OpenFindings          []Finding             `json:"open_findings"`
	RefusedProviderEvents []views.ProviderEvent `json:"refused_provider_events"`
}

// Reconciliation lists payouts where our status and the provider's disagree, or where the
// provider has gone quiet. The reconcile job finds the quiet ones on a schedule.
func (c Console) Reconciliation(ctx context.Context, limit int32) (Reconciliation, error) {
	findings, err := c.Q.OpenFindings(ctx, limit)
	if err != nil {
		return Reconciliation{}, err
	}
	refused, err := c.Q.RefusedProviderEvents(ctx, limit)
	if err != nil {
		return Reconciliation{}, err
	}
	out := Reconciliation{OpenFindings: []Finding{}, RefusedProviderEvents: views.ProviderEventsOf(refused)}
	for _, f := range findings {
		out.OpenFindings = append(out.OpenFindings, Finding{
			WithdrawalID: f.WithdrawalID, Kind: f.Kind, StatusAtDetection: f.StatusAtDetection,
			Message: f.Message, DetectedAt: f.DetectedAt,
		})
	}
	return out, nil
}
