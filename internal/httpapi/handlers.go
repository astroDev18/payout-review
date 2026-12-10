package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/auth"
	"payoutreview/internal/cases"
	"payoutreview/internal/compliance"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/ingest"
	"payoutreview/internal/intake"
	"payoutreview/internal/ops"
	"payoutreview/internal/provider"
	"payoutreview/internal/recheck"
	"payoutreview/internal/review"
	"payoutreview/internal/shadow"
	"payoutreview/internal/store"
	"payoutreview/internal/tracking"
	"payoutreview/internal/unknowns"
	"payoutreview/internal/views"
)

// Request and response bodies that belong to no service. api/openapi.yaml documents each.
type receipt struct {
	ID                uuid.UUID               `json:"id"`
	ExternalReference string                  `json:"external_reference"`
	Status            domain.WithdrawalStatus `json:"status"`
	RequestedAt       time.Time               `json:"requested_at"`
}

type holdRequest struct {
	Note string `json:"note"`
}

type assignRequest struct {
	ReviewerID string `json:"reviewer_id"`
}

// caseDetail is one case: its envelope, and for a withdrawal the investigation the caller may see.
type caseDetail struct {
	Case       cases.Case           `json:"case"`
	Withdrawal *views.Investigation `json:"withdrawal"`
	Processor  *processorDetail     `json:"processor"` // For cases a processor opened.
	Alert      *alertDetail         `json:"alert"`     // For alert cases.
}

type shadowRequest struct {
	Items []shadow.Item `json:"items"`
}

// --- Platform: the operator's wallet submits withdrawals and polls their status. ---

// ingestCustomer stores one customer's upstream snapshot; resending the same one changes nothing.
func (s *Server) ingestCustomer(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var snapshot ingest.Snapshot
	if err := decodeJSON(r, &snapshot); err != nil {
		return err
	}
	var result ingest.Result
	err := s.inTx(r, func(q *db.Queries) error {
		var err error
		if result, err = ingest.Apply(r.Context(), q, actor(r, caller), r.PathValue("id"), snapshot); err != nil {
			return err
		}
		// The snapshot's trades, stored and checked in the same transaction. A promo bonus may have
		// been released, so a customer with promo bonuses is checked even without new trades.
		trades, err := s.storeTrades(r, q, snapshot.CustomerTrades(result.CustomerID), "trades")
		if err != nil {
			return err
		}
		if len(trades.Customers) == 0 && hasPromoBonus(snapshot) {
			trades.Customers = []string{result.CustomerID}
		}
		if result.TradeReviews, err = s.checkTrades(r, q, trades.Customers, "snapshot"); err != nil {
			return err
		}
		// New data can clear (or add) a hold, so the customer's open withdrawals are checked again.
		// The trigger is the snapshot's own hash: resending the same snapshot re-checks nothing.
		body, err := json.Marshal(snapshot)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		_, err = recheck.Customer(r.Context(), recheck.Env{
			Q: q, Now: s.now(), Actor: actor(r, caller), Policy: s.activePolicy(q), Narrator: s.narrator,
		}, result.CustomerID, "snapshot:"+result.CustomerID+":"+hex.EncodeToString(sum[:]))
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Server) submitWithdrawal(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	key, err := uuid.Parse(r.Header.Get("Idempotency-Key"))
	if err != nil {
		return domain.Invalid(
			domain.Problem{
				Field:   "Idempotency-Key",
				Code:    "invalid_idempotency_key",
				Message: "Send a new UUID per withdrawal, unchanged on retry.",
			},
		)
	}
	var request intake.Request
	if err := decodeJSON(r, &request); err != nil {
		return err
	}
	var result intake.Result
	err = s.inTx(r, func(q *db.Queries) error {
		policy, err := s.activePolicy(q)(r.Context())
		if err != nil {
			return err
		}
		result, err = intake.Submit(r.Context(), q, intake.Submission{
			Actor: actor(r, caller), Now: s.now(), IdempotencyKey: key, Request: request,
			Policy: policy, Narrator: s.narrator,
		})
		return err
	})
	if err != nil {
		return err
	}
	status := http.StatusCreated
	if !result.Created {
		status = http.StatusOK // An identical retry: the original, never a second withdrawal.
	}
	writeJSON(w, status, receipt{
		ID:                result.Withdrawal.ID,
		ExternalReference: result.Withdrawal.ExternalReference,
		Status:            result.Withdrawal.Status,
		RequestedAt:       result.Withdrawal.RequestedAt,
	})
	return nil
}

func (s *Server) trackWithdrawal(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) { return tracking.Track(r.Context(), q, id) })
}

// --- Reviewers ---

func (s *Server) desk(r *http.Request, caller auth.Caller, q *db.Queries) review.Desk {
	return review.Desk{
		Q: q, Reviewer: actor(r, caller), Now: s.now(), Policy: s.activePolicy(q), Narrator: s.narrator,
	}
}

func (s *Server) reviewerQueue(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return s.desk(r, caller, q).Queue(r.Context(), limit, offset)
	})
}

func (s *Server) reviewerAssigned(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return s.desk(r, caller, q).Assigned(r.Context(), limit, offset)
	})
}

// onWithdrawal runs one desk action, such as review.Desk.Claim, on the withdrawal in the path.
func (s *Server) onWithdrawal(
	action func(review.Desk, context.Context, uuid.UUID) (views.Investigation, error),
) authedHandler {
	return func(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		return s.respond(w, r, func(q *db.Queries) (any, error) {
			return action(s.desk(r, caller, q), r.Context(), id)
		})
	}
}

func (s *Server) reviewerHold(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var body holdRequest
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return s.desk(r, caller, q).Hold(r.Context(), id, body.Note)
	})
}

func (s *Server) reviewerDecide(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var body review.DecisionRequest
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return s.desk(r, caller, q).Decide(r.Context(), id, body)
	})
}

// --- Ops admins ---

func (s *Server) console(r *http.Request, caller auth.Caller, q *db.Queries) ops.Console {
	return ops.Console{Q: q, Admin: actor(r, caller), Now: s.now(), Policy: s.activePolicy(q)}
}

func (s *Server) opsSearch(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	var status *domain.WithdrawalStatus
	if raw := r.URL.Query().Get("status"); raw != "" {
		value := domain.WithdrawalStatus(raw)
		status = &value
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return s.console(r, caller, q).Search(r.Context(), status, limit, offset)
	})
}

func (s *Server) opsGet(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	return s.respond(
		w,
		r,
		func(q *db.Queries) (any, error) { return s.console(r, caller, q).Get(r.Context(), id) },
	)
}

func (s *Server) opsAssign(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var body assignRequest
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return s.console(r, caller, q).Assign(r.Context(), id, body.ReviewerID)
	})
}

func (s *Server) opsWorkload(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	return s.respond(
		w,
		r,
		func(q *db.Queries) (any, error) { return s.console(r, caller, q).Workload(r.Context()) },
	)
}

func (s *Server) opsReconciliation(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	limit, err := intParam(r, "limit", 100, 1, 500)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return s.console(r, caller, q).Reconciliation(r.Context(), limit)
	})
}

func (s *Server) opsShadowRun(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	var body shadowRequest
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	var report shadow.Report
	err := store.InReadOnlyTx(r.Context(), s.pool, func(q *db.Queries) error {
		policy, err := s.activePolicy(q)(r.Context())
		if err != nil {
			return err
		}
		report, err = shadow.Score(r.Context(), q, body.Items, policy)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, report)
	return nil
}

// --- Finance and compliance: read-only. ---

func (s *Server) complianceDecisions(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	return s.respond(
		w,
		r,
		func(q *db.Queries) (any, error) { return compliance.Decisions(r.Context(), q, limit, offset) },
	)
}

func (s *Server) complianceAudit(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) { return compliance.Trail(r.Context(), q, id) })
}

func (s *Server) complianceSARs(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	return s.respond(
		w,
		r,
		func(q *db.Queries) (any, error) { return compliance.SARCandidates(r.Context(), q, limit, offset) },
	)
}

func (s *Server) customerProfile(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	customerID := r.PathValue("id")
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return views.LoadCustomerProfile(r.Context(), q, customerID)
	})
}

// --- Support ---

func (s *Server) supportFind(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	reference := strings.TrimSpace(r.URL.Query().Get("external_reference"))
	customerID := strings.TrimSpace(r.URL.Query().Get("customer_id"))
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		switch {
		case reference != "":
			return tracking.TrackByReference(r.Context(), q, reference)
		case customerID != "":
			return tracking.TrackCustomer(r.Context(), q, customerID, limit, offset)
		default:
			return nil, domain.Invalid(
				domain.Problem{
					Field:   "customer_id",
					Code:    "search_term_required",
					Message: "Give a customer_id or an external_reference.",
				},
			)
		}
	})
}

// --- Customers: their own withdrawals, status only. ---

func (s *Server) customerList(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return tracking.CustomerWithdrawals(r.Context(), q, *caller.CustomerID, limit, offset)
	})
}

func (s *Server) customerGet(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return tracking.CustomerWithdrawal(r.Context(), q, *caller.CustomerID, id)
	})
}

// --- Payment provider callbacks ---

func (s *Server) providerEvent(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		writeError(w, r, invalidBody(err))
		return
	}
	if !provider.Verify(s.providerSecret, body, r.Header.Get(provider.SignatureHeader)) {
		writeError(w, r, domain.NotAuthenticated(domain.Problem{
			Field: provider.SignatureHeader, Code: "invalid_signature", Message: "The callback signature is invalid.",
		}))
		return
	}
	// Unknown fields are ignored here, unlike our own endpoints: providers add fields over time.
	var event provider.Event
	if err := json.Unmarshal(body, &event); err != nil {
		writeError(w, r, invalidBody(err))
		return
	}
	digest := sha256.Sum256(body)
	var ack provider.Ack
	err = s.inTx(r, func(q *db.Queries) error {
		ack, err = provider.Receive(
			r.Context(),
			q,
			event,
			hex.EncodeToString(digest[:]),
			traceIDFrom(r.Context()),
			s.now(),
		)
		return err
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	// 200 for every authentic event, refused ones included, so the provider stops retrying;
	// refusals surface in /ops/reconciliation instead.
	writeJSON(w, http.StatusOK, ack)
}

// respond runs fn in one transaction and writes its result as 200 JSON.
func (s *Server) respond(w http.ResponseWriter, r *http.Request, fn func(q *db.Queries) (any, error)) error {
	var result any
	err := s.inTx(r, func(q *db.Queries) error {
		var err error
		result, err = fn(q)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

// --- Cases: the unified queue over every case type. ---

func (s *Server) listCases(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	limit, offset, err := page(r)
	if err != nil {
		return err
	}
	query := r.URL.Query()
	optional := func(name string) *string {
		if value := query.Get(name); value != "" {
			return &value
		}
		return nil
	}
	filter := cases.Filter{
		CaseType: optional("case_type"), Status: optional("status"),
		AssigneeID: optional("assignee_id"), CustomerID: optional("customer_id"),
	}
	if caller.Role == domain.RoleReviewer {
		filter.VisibleTo = &caller.UserID
	}
	yes, no := true, false
	switch query.Get("view") {
	case "":
	case "open":
		filter.Open = &yes
	case "mine":
		filter.Open, filter.AssigneeID = &yes, &caller.UserID
	case "unclaimed":
		filter.Open, filter.Unclaimed = &yes, &yes
	case "handled":
		filter.Open = &no
	default:
		return domain.Invalid(domain.Problem{Field: "view", Code: "invalid_view", Message: "open, mine, unclaimed or handled."})
	}
	if raw := query.Get("after"); raw != "" {
		at, id, ok := strings.Cut(raw, "_")
		waiting, err1 := time.Parse(time.RFC3339Nano, at)
		parsed, err2 := uuid.Parse(id)
		if !ok || err1 != nil || err2 != nil {
			return domain.Invalid(domain.Problem{Field: "after", Code: "invalid_cursor", Message: "The next_cursor of the previous page."})
		}
		filter.After = &cases.Cursor{WaitingSince: waiting, ID: parsed}
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		// One unrecognised-value cause ("bet status|graded"): only the cases it holds.
		if raw := query.Get("cause"); raw != "" {
			field, value, _ := strings.Cut(raw, "|")
			causes, err := unknowns.Causes(r.Context(), q)
			if err != nil {
				return nil, err
			}
			filter.IDs = []uuid.UUID{}
			for _, c := range causes {
				if c.Field == field && c.Value == value {
					filter.IDs = c.CaseIDs
				}
			}
		}
		list, err := cases.List(r.Context(), q, filter, limit, offset)
		if err == nil && len(list) == int(limit) {
			last := list[len(list)-1]
			w.Header().Set("X-Next-Cursor", last.WaitingSince.UTC().Format(time.RFC3339Nano)+"_"+last.ID.String())
		}
		return list, err
	})
}

// caseOverview is the queue's counts: the summary cards and each tab's total.
type caseOverview struct {
	Open             int64      `json:"open"`
	Mine             int64      `json:"mine"`
	Unclaimed        int64      `json:"unclaimed"`
	Handled          int64      `json:"handled"`
	HandledToday     int64      `json:"handled_today"`
	HandledTodayByMe int64      `json:"handled_today_by_me"`
	OldestUnclaimed  *time.Time `json:"oldest_unclaimed"`
	CaseTypes        []string   `json:"case_types"`
}

func (s *Server) casesOverview(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	query := r.URL.Query()
	// The start of the caller's day, from the browser; else the last 24 hours.
	todayFrom := s.now().Add(-24 * time.Hour)
	if raw := query.Get("today_from"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return domain.Invalid(domain.Problem{Field: "today_from", Code: "invalid_time", Message: "An RFC 3339 time."})
		}
		todayFrom = t
	}
	params := db.CaseOverviewParams{Me: caller.UserID, TodayFrom: todayFrom, FinalStatuses: cases.FinalStatuses}
	if v := query.Get("case_type"); v != "" {
		params.CaseType = &v
	}
	if caller.Role == domain.RoleReviewer {
		params.VisibleTo = &caller.UserID
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		row, err := q.CaseOverview(r.Context(), params)
		if err != nil {
			return nil, err
		}
		types, err := q.CaseTypesInUse(r.Context())
		if err != nil {
			return nil, err
		}
		out := caseOverview{Open: row.Open, Mine: row.Mine, Unclaimed: row.Unclaimed, Handled: row.Handled,
			HandledToday: row.HandledToday, HandledTodayByMe: row.HandledTodayByMe, CaseTypes: types}
		if row.OldestUnclaimed.Unix() > 0 {
			t := row.OldestUnclaimed
			out.OldestUnclaimed = &t
		}
		return out, nil
	})
}

func (s *Server) getCase(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		c, err := cases.Get(r.Context(), q, id)
		if err != nil {
			return nil, err
		}
		if c.CaseType != "withdrawal" {
			if caller.Role == domain.RoleReviewer && c.AssigneeID != nil && *c.AssigneeID != caller.UserID {
				return nil, cases.NotYours()
			}
			if c.CaseType == "alert" {
				detail, err := s.alertDetail(r, q, c.ID)
				return caseDetail{Case: cases.View(c), Alert: detail}, err
			}
			detail, err := s.processorDetail(r, q, c.ID)
			return caseDetail{Case: cases.View(c), Processor: detail}, err
		}
		// Reviewers see a withdrawal's evidence once it's theirs; an unclaimed one shows only its
		// envelope, so they can claim it. That keeps cherry-picking and data exposure down.
		if caller.Role == domain.RoleReviewer && c.AssigneeID == nil {
			return caseDetail{Case: cases.View(c)}, nil
		}
		// Otherwise the same access rules as the withdrawal's own routes.
		var investigation views.Investigation
		if caller.Role == domain.RoleReviewer {
			investigation, err = s.desk(r, caller, q).Get(r.Context(), id)
		} else {
			investigation, err = s.console(r, caller, q).Get(r.Context(), id)
		}
		if err != nil {
			return nil, err
		}
		return caseDetail{Case: cases.View(c), Withdrawal: &investigation}, nil
	})
}

func (s *Server) claimCase(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		c, err := cases.Get(r.Context(), q, id)
		if err != nil {
			return nil, err
		}
		if c.CaseType == "withdrawal" {
			// Claiming a withdrawal re-runs its checks, so it goes through the reviewer desk.
			investigation, err := s.desk(r, caller, q).Claim(r.Context(), id)
			if err != nil {
				return nil, err
			}
			claimed, err := cases.Get(r.Context(), q, id)
			return caseDetail{Case: cases.View(claimed), Withdrawal: &investigation}, err
		}
		claimed, err := cases.Claim(r.Context(), q, id, actor(r, caller), s.now())
		if err != nil {
			return nil, err
		}
		if claimed.CaseType == "alert" {
			detail, err := s.alertDetail(r, q, id)
			return caseDetail{Case: cases.View(claimed), Alert: detail}, err
		}
		detail, err := s.processorDetail(r, q, id)
		return caseDetail{Case: cases.View(claimed), Processor: detail}, err
	})
}
