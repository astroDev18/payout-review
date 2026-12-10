package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/store"
	"payoutreview/internal/worker"
)

// QuietAfter is how long an inbound feed can go without sending anything before the
// integrations page calls it quiet. Quiet isn't broken (nights are quiet), but a feed that
// stopped is the failure that otherwise goes unnoticed: cases wait on data that never comes.
const QuietAfter = time.Hour

// Integration is one partner connection as the ops team sees it.
type Integration struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Direction string `json:"direction"` // in: they send to us; out: we call them.
	// What it's connected to: an adapter name, "simulator", "manual" or "off".
	Connection string     `json:"connection"`
	Simulated  bool       `json:"simulated"`
	State      string     `json:"state"` // ok, quiet, never, attention, manual, off
	LastAt     *time.Time `json:"last_at"`
	Last24h    *int64     `json:"last_24h"` // Received in the last day, for a feed.
	Waiting    *int64     `json:"waiting"`  // Queued to go out, for a partner we call.
	Detail     string     `json:"detail"`
}

type integrationsPage struct {
	CheckedAt         time.Time     `json:"checked_at"`
	QuietAfterMinutes int           `json:"quiet_after_minutes"`
	Integrations      []Integration `json:"integrations"`
}

// GET /ops/integrations: every partner, whether it's live, simulated or off, and when it last
// worked. Read-only.
func (s *Server) opsIntegrations(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	now := s.now()
	since := now.Add(-24 * time.Hour)
	var in db.InboundActivityRow
	var out db.OutboundBacklogRow
	var processors []db.ProcessorActivityRow
	var alertSources []db.AlertSourceActivityRow
	var refused []db.RefusedIntakeRow
	err := store.InReadOnlyTx(r.Context(), s.pool, func(q *db.Queries) error {
		var err error
		if in, err = q.InboundActivity(r.Context(), since); err != nil {
			return err
		}
		if out, err = q.OutboundBacklog(r.Context(), since); err != nil {
			return err
		}
		if processors, err = q.ProcessorActivity(r.Context(), since); err != nil {
			return err
		}
		if alertSources, err = q.AlertSourceActivity(r.Context(), since); err != nil {
			return err
		}
		refused, err = q.RefusedIntake(r.Context(), since)
		return err
	})
	if err != nil {
		return err
	}
	var workers []worker.Status
	if s.workerHealth != nil {
		workers = s.workerHealth(now)
	}
	partners := partnerSetup{
		Admin: "none", AdminMode: "", Vendor: "off", Helpdesk: "off", Slack: len(s.slackSecrets) > 0,
	}
	if s.admin != nil {
		partners.Admin, partners.AdminMode = s.admin.Name(), s.admin.Mode()
	}
	if s.vendor != nil {
		partners.Vendor = s.vendor.Name()
	}
	if s.helpdesk != nil {
		partners.Helpdesk = s.helpdesk.Name()
	}
	writeJSON(w, http.StatusOK, integrationsPage{
		CheckedAt: now, QuietAfterMinutes: int(QuietAfter.Minutes()),
		Integrations: buildIntegrations(now, partners, in, out, processors, alertSources, refused, workers),
	})
	return nil
}

// partnerSetup is what this deployment is connected to.
type partnerSetup struct {
	Admin, AdminMode, Vendor, Helpdesk string
	Slack                              bool
}

// buildIntegrations turns activity into one row per partner. Pure, so its rules are tested
// without a database.
func buildIntegrations(now time.Time, p partnerSetup, in db.InboundActivityRow, out db.OutboundBacklogRow,
	processors []db.ProcessorActivityRow, alertSources []db.AlertSourceActivityRow,
	refused []db.RefusedIntakeRow, workers []worker.Status) []Integration {

	stale := map[string]bool{}
	for _, w := range workers {
		stale[w.Name] = w.Stale
	}
	feed := func(key, name, connection string, last time.Time, day int64, detail string) Integration {
		i := Integration{Key: key, Name: name, Direction: "in", Connection: connection, Last24h: &day, Detail: detail}
		if !last.Equal(epoch) {
			i.LastAt = &last
		}
		switch {
		case i.LastAt == nil:
			i.State = "never"
		case now.Sub(last) > QuietAfter:
			// How long it's been quiet is the Last worked column; the detail stays what the feed is.
			i.State = "quiet"
		default:
			i.State = "ok"
		}
		return i
	}

	list := []Integration{
		feed("customer_data", "Customer data (snapshots)", "api", in.SnapshotsLastAt, in.SnapshotsDay,
			"Accounts, deposits, bets, bonuses and the ledger, from the operator's platform."),
		feed("withdrawals", "Withdrawals", "api", in.WithdrawalsLastAt, in.WithdrawalsDay,
			"Withdrawal requests from the operator's wallet."),
	}
	if !in.ProviderLastAt.Equal(epoch) {
		list = append(list, feed("provider_callbacks", "Payout provider callbacks", "api", in.ProviderLastAt, in.ProviderDay, ""))
	}
	for _, row := range processors {
		i := feed("processor:"+row.Adapter, "Processor: "+row.Adapter, row.Adapter, row.LastAt, row.EventsDay, "")
		i.Simulated = strings.Contains(row.Adapter, "simulator")
		if strings.Contains(row.Adapter, "example") {
			// Built from the processor's public docs, not from a partner's own spec: not live yet.
			i.Simulated = true
			i.Detail = joinDetail(i.Detail, "An example adapter from public docs; a pilot replaces it with the processor's own spec.")
		}
		if row.UnknownDay > 0 {
			i.State = "attention"
			i.Detail = joinDetail(fmt.Sprintf("%d events in the last day carried a status word nobody has mapped yet.", row.UnknownDay), i.Detail)
		}
		list = append(list, i)
	}
	for _, row := range alertSources {
		list = append(list, feed("alerts:"+row.Source, "Alerts: "+row.Source, "webhook", row.LastAt, row.EventsDay, ""))
	}
	for _, row := range refused { // One row per route, in route order.
		n, last := row.Refused, row.LastAt
		list = append(list, Integration{
			Key: "refused:" + row.Route, Name: "Refused at " + row.Route, Direction: "in", Connection: row.Route, State: "attention",
			Last24h: &n, LastAt: &last, Detail: "Requests turned away in the last day (bad signature, unknown channel or malformed). See Alert intake.",
		})
	}

	// The operator's admin, where approved account actions are written back.
	admin := Integration{Key: "operator_admin", Name: "Operator admin (account actions)", Direction: "out",
		Connection: p.Admin, Simulated: strings.Contains(p.Admin, "simulator")}
	pending := out.WriteBacksPending
	admin.Waiting = &pending
	if !out.WriteBacksLastAppliedAt.Equal(epoch) {
		last := out.WriteBacksLastAppliedAt
		admin.LastAt = &last
	}
	switch {
	case p.AdminMode == "manual":
		admin.State = "manual"
		admin.Waiting = &out.WriteBacksAwaitingPerson
		admin.Detail = fmt.Sprintf("%d approved actions waiting for a person to apply them in the admin.", out.WriteBacksAwaitingPerson)
	case p.AdminMode == "":
		admin.State = "off"
	case out.WriteBacksFailedDay > 0 || out.WriteBacksRetrying > 0 || stale["write-backs"]:
		admin.State = "attention"
		admin.Detail = fmt.Sprintf("%d retrying, %d failed in the last day (each failure opens a case).", out.WriteBacksRetrying, out.WriteBacksFailedDay)
	default:
		admin.State = "ok"
	}
	list = append(list, admin)

	vendor := Integration{Key: "kyc_vendor", Name: "KYC / document vendor", Direction: "out", Connection: p.Vendor,
		Simulated: strings.Contains(p.Vendor, "simulator")}
	switch {
	case p.Vendor == "off":
		vendor.State, vendor.Detail = "off", "Not connected: document requests are refused here."
	case out.VendorUnreachable > 0 || stale["documents"]:
		waiting := out.VendorWaiting
		vendor.Waiting = &waiting
		vendor.State = "attention"
		vendor.Detail = fmt.Sprintf("%d document requests can't reach the vendor; they're retried with backoff.", out.VendorUnreachable)
	default:
		waiting := out.VendorWaiting
		vendor.Waiting = &waiting
		vendor.State = "ok"
	}
	list = append(list, vendor)

	helpdesk := Integration{Key: "helpdesk", Name: "Helpdesk (customer messages)", Direction: "out", Connection: p.Helpdesk,
		Simulated: strings.Contains(p.Helpdesk, "simulator"), State: "ok",
		Detail: "Called only when a person presses send; a refusal shows on the message."}
	if p.Helpdesk == "off" {
		helpdesk.State, helpdesk.Detail = "off", "Not connected: drafted messages can't be sent from here."
	}
	list = append(list, helpdesk)

	slack := Integration{Key: "slack", Name: "Slack (alert outcomes, escalations)", Direction: "out", Connection: "slack"}
	switch {
	case !p.Slack:
		slack.State, slack.Connection, slack.Detail = "off", "off", "Not connected."
	case out.SlackRetrying > 0 || stale["slack-outcomes"]:
		slack.State = "attention"
		slack.Detail = fmt.Sprintf("%d posts retrying.", out.SlackRetrying)
	default:
		slack.State = "ok"
	}
	if p.Slack {
		unsent := out.SlackUnsent
		slack.Waiting = &unsent
		if !out.SlackLastSentAt.Equal(epoch) {
			last := out.SlackLastSentAt
			slack.LastAt = &last
		}
	}
	list = append(list, slack)
	return list
}

var epoch = time.Unix(0, 0).UTC()

func joinDetail(a, b string) string {
	if b == "" {
		return a
	}
	return a + " " + b
}
