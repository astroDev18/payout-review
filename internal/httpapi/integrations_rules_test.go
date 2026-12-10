package httpapi

import (
	"testing"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/worker"
)

// The rules that turn activity into a state, without a database.
func TestIntegrationStates(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	never := db.InboundActivityRow{SnapshotsLastAt: epoch, WithdrawalsLastAt: epoch, ProviderLastAt: epoch}
	byKey := func(list []Integration) map[string]Integration {
		out := map[string]Integration{}
		for _, i := range list {
			out[i.Key] = i
		}
		return out
	}

	// A pilot on day one: manual write-backs, documents and messages off, Slack off.
	rows := byKey(buildIntegrations(now, partnerSetup{Admin: "manual", AdminMode: "manual", Vendor: "off", Helpdesk: "off"},
		never, db.OutboundBacklogRow{WriteBacksAwaitingPerson: 2, WriteBacksLastAppliedAt: epoch, SlackLastSentAt: epoch}, nil, nil, nil, nil))
	if rows["customer_data"].State != "never" || rows["operator_admin"].State != "manual" || *rows["operator_admin"].Waiting != 2 ||
		rows["kyc_vendor"].State != "off" || rows["helpdesk"].State != "off" || rows["slack"].State != "off" {
		t.Fatalf("day one: %+v", rows)
	}
	if _, shown := rows["provider_callbacks"]; shown {
		t.Fatal("the legacy provider callback shows only once it has been used")
	}

	// A processor sending status words nobody mapped needs attention, as does refused intake, a
	// write-back retrying, or a stale worker.
	recent := now.Add(-5 * time.Minute)
	rows = byKey(buildIntegrations(now, partnerSetup{Admin: "http:admin.example", AdminMode: "api", Vendor: "kyc-simulator", Helpdesk: "off", Slack: true},
		db.InboundActivityRow{SnapshotsLastAt: recent, SnapshotsDay: 40, WithdrawalsLastAt: now.Add(-5 * time.Hour), ProviderLastAt: epoch},
		db.OutboundBacklogRow{WriteBacksPending: 1, WriteBacksRetrying: 1, WriteBacksLastAppliedAt: epoch, SlackLastSentAt: epoch},
		[]db.ProcessorActivityRow{{Adapter: "aeropay_example", LastAt: recent, EventsDay: 9, UnknownDay: 2}},
		nil, []db.RefusedIntakeRow{{Route: "slack", Refused: 3, LastAt: recent}},
		[]worker.Status{{Name: "slack-outcomes", Stale: true}}))
	if rows["customer_data"].State != "ok" || rows["withdrawals"].State != "quiet" {
		t.Fatalf("feeds: %+v %+v", rows["customer_data"], rows["withdrawals"])
	}
	if p := rows["processor:aeropay_example"]; p.State != "attention" || !p.Simulated {
		t.Fatalf("processor %+v", p)
	}
	if rows["refused:slack"].State != "attention" || rows["operator_admin"].State != "attention" || rows["slack"].State != "attention" {
		t.Fatalf("attention: %+v %+v %+v", rows["refused:slack"], rows["operator_admin"], rows["slack"])
	}
	if !rows["kyc_vendor"].Simulated || rows["operator_admin"].Simulated {
		t.Fatalf("simulated flags: %+v %+v", rows["kyc_vendor"], rows["operator_admin"])
	}
}
