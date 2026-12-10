package processor

import (
	"fmt"
	"sort"
	"time"

	"payoutreview/internal/domain"
)

// The four adapters, as specs. A real processor's export becomes a new spec plus a test fixture,
// not new parsing code.
var adapters = map[string]Adapter{
	domain.ProcessorGeneric:          generic,
	domain.ProcessorAeropayExample:   aeropayExample,
	domain.ProcessorPayNearMeExample: payNearMeExample,
	domain.ProcessorSimulator:        simulator,
}

// Lookup returns the named adapter, or a not-found naming the ones that exist.
func Lookup(name string) (Adapter, error) {
	if adapter, ok := adapters[name]; ok {
		return adapter, nil
	}
	return nil, domain.NotFound(domain.Problem{
		Field: "adapter", Code: "unknown_adapter", Message: fmt.Sprintf("No processor adapter %q.", name),
	})
}

// All lists every adapter, by name.
func All() []Adapter {
	names := make([]string, 0, len(adapters))
	for name := range adapters {
		names = append(names, name)
	}
	sort.Strings(names)
	list := make([]Adapter, 0, len(names))
	for _, name := range names {
		list = append(list, adapters[name])
	}
	return list
}

// generic is our own format, for an operator's in-house processor or a relay. Its payout words
// are the ones /provider/events has always taken.
var generic = spec{
	info: Info{
		Name: domain.ProcessorGeneric, Label: "Generic",
		Basis:           "Our own documented format (docs/partner-guide.md). Any processor can be relayed into it.",
		Signature:       "hex HMAC-SHA256 of the raw body, in X-Provider-Signature",
		SignatureHeader: "X-Provider-Signature", WebhookEncoding: "json",
		ReportColumns: []string{"item_id", "kind", "transaction_id", "reference", "status", "amount", "reason_code", "occurred_at", "transaction_date"},
		ReportDates:   "RFC 3339, e.g. 2026-11-26T15:04:05Z", ReportAmounts: "dollars, e.g. 25.00",
	},
	scheme: bodyHMAC{header: "X-Provider-Signature"},
	webhook: fields{
		EventID: "event_id", Kind: "kind", ItemRef: "item_id", TransactionID: "transaction_id",
		Reference: "reference", Status: "status", Amount: "amount_cents", ReasonCode: "reason_code",
		OccurredAt: "occurred_at", TransactionDate: "transaction_date",
	},
	report: fields{
		Kind: "kind", ItemRef: "item_id", TransactionID: "transaction_id", Reference: "reference",
		Status: "status", Amount: "amount", ReasonCode: "reason_code", OccurredAt: "occurred_at",
		TransactionDate: "transaction_date",
	},
	kinds: map[string]Kind{"deposit": KindDeposit, "payout": KindPayout},
	// The webhook carries cents, as /provider/events always has; the report states dollars.
	amounts: "cents", reportAmounts: "dollars", times: time.RFC3339,
	statuses: StatusMap{
		KindPayout: {"received": PayoutReceived, "paid": PayoutPaid, "failed": PayoutFailed},
		KindDeposit: {
			"pending": DepositPending, "settled": DepositSettled, "declined": DepositDeclined,
			"returned": DepositReturned, "charged_back": DepositChargedBack, "chargeback_reversed": ChargebackReversed,
		},
	},
}

// aeropayExample is shaped after Aeropay's public developer docs: webhooks with a topic, data
// and date, signed in an ap-signature header, and transactions that are pending, then completed,
// declined or refunded. It is an example built from public documentation, not a partnership.
// Assumed, and to be confirmed against a real export: the signature algorithm (taken to be hex
// HMAC-SHA256 of the body), the field names inside data, and the report columns.
var aeropayExample = spec{
	info: Info{
		Name: domain.ProcessorAeropayExample, Label: "Aeropay-shaped example", Example: true,
		Basis: "Example built from Aeropay's public developer documentation, not a partnership. From the docs: " +
			"the topic/data/date envelope, the ap-signature header, and the pending, completed, declined and refunded " +
			"states. Assumed until a real export is in hand: the signature algorithm, the field names inside data, " +
			"and the report layout.",
		Sources:         []string{"https://dev.aero.inc/docs/webhooks-1", "https://dev.aero.inc/docs/webhook-security"},
		Signature:       "hex HMAC-SHA256 of the raw body, in ap-signature (algorithm assumed)",
		SignatureHeader: "ap-signature", WebhookEncoding: "json",
		ReportColumns: []string{"Transaction ID", "Merchant Reference", "Type", "Status", "Amount", "Return Code", "Date"},
		ReportDates:   "e.g. 2026-11-26 15:04:05, in UTC", ReportAmounts: "dollars, e.g. 25.00",
	},
	scheme: bodyHMAC{header: "ap-signature"},
	webhook: fields{
		EventID: "id", Kind: "data.type", TransactionID: "data.transactionId", Reference: "data.merchantReference",
		Status: "data.status", Amount: "data.amount", ReasonCode: "data.returnCode", OccurredAt: "date",
	},
	report: fields{
		TransactionID: "Transaction ID", Reference: "Merchant Reference", Kind: "Type", Status: "Status",
		Amount: "Amount", ReasonCode: "Return Code", OccurredAt: "Date",
	},
	// Pay-by-bank: a debit pulls the customer's money in, a credit pays out.
	kinds:   map[string]Kind{"debit": KindDeposit, "credit": KindPayout},
	amounts: "dollars", times: time.RFC3339, reportTimes: "2006-01-02 15:04:05", itemRefIsTransaction: true,
	// "refunded" is deliberately not mapped: what a refund means for a payout review is a
	// decision for the operator, not a guess.
	statuses: StatusMap{
		KindDeposit: {"pending": DepositPending, "completed": DepositSettled, "declined": DepositDeclined, "returned": DepositReturned},
		KindPayout:  {"pending": PayoutReceived, "completed": PayoutPaid, "declined": PayoutFailed},
	},
}

// payNearMeExample is shaped after PayNearMe's public callback docs: form-style callbacks whose
// signature is an HMAC carried as a parameter, retried every minute until acknowledged. It is an
// example built from public documentation, not a partnership. Assumed: the parameter names, the
// exact string that is signed, the status words and the report layout.
var payNearMeExample = spec{
	info: Info{
		Name: domain.ProcessorPayNearMeExample, Label: "PayNearMe-shaped example", Example: true,
		Basis: "Example built from PayNearMe's public callback documentation, not a partnership. From the docs: " +
			"server-side callbacks carrying an HMAC signature parameter, retried until acknowledged. Assumed until a real " +
			"export is in hand: the parameter names, the exact string signed, the status words and the report layout.",
		Sources: []string{
			"https://apidocs.paynearme.com/devdocs/docs/callbacks-overview",
			"https://apidocs.paynearme.com/devdocs/docs/using-confirmation-callbacks",
		},
		Signature:       "a signature parameter: hex HMAC-SHA256 of the other parameters sorted by name, with timestamp (assumed construction)",
		WebhookEncoding: "form",
		ReportColumns:   []string{"PNM Payment ID", "PNM Event ID", "Site Order ID", "Type", "Status", "Amount", "Reason", "Timestamp"},
		ReportDates:     "RFC 3339, e.g. 2026-11-26T15:04:05Z", ReportAmounts: "dollars, e.g. 25.00",
	},
	scheme: formHMAC{param: "signature", timestampParam: "timestamp", tolerance: 15 * time.Minute},
	webhook: fields{
		EventID: "pnm_callback_id", ItemRef: "pnm_event_identifier", TransactionID: "pnm_payment_identifier",
		Reference: "site_order_identifier", Kind: "type", Status: "status", Amount: "payment_amount",
		ReasonCode: "reason", OccurredAt: "event_date",
	},
	report: fields{
		ItemRef: "PNM Event ID", TransactionID: "PNM Payment ID", Reference: "Site Order ID", Kind: "Type",
		Status: "Status", Amount: "Amount", ReasonCode: "Reason", OccurredAt: "Timestamp",
	},
	kinds:   map[string]Kind{"payment": KindDeposit, "disbursement": KindPayout},
	amounts: "dollars", times: time.RFC3339, itemRefIsTransaction: true,
	statuses: StatusMap{
		KindDeposit: {
			"pending": DepositPending, "paid": DepositSettled, "declined": DepositDeclined, "reversed": DepositReturned,
			"chargeback": DepositChargedBack, "chargeback_reversal": ChargebackReversed,
		},
		KindPayout: {"disbursement_sent": PayoutReceived, "disbursement_complete": PayoutPaid, "disbursement_failed": PayoutFailed},
	},
}

// simulator is the demo's and the eval's processor. It signs with a timestamp, so replay, stale
// timestamps and key rotation are exercised, and it uses short status codes unlike the others,
// so the mapping is exercised too.
var simulator = spec{
	info: Info{
		Name: domain.ProcessorSimulator, Label: "Simulator",
		Basis:           "Our test processor, for the demo and the eval. Not a real processor.",
		Signature:       "t=<unix seconds>,v1=<hex HMAC-SHA256 of t.body> in Simulator-Signature, refused outside 5 minutes",
		SignatureHeader: "Simulator-Signature", WebhookEncoding: "json",
		ReportColumns: []string{"item_id", "kind", "transaction_id", "reference", "status", "amount", "reason_code", "occurred_at"},
		ReportDates:   "RFC 3339, e.g. 2026-11-26T15:04:05Z", ReportAmounts: "dollars, e.g. 25.00",
	},
	scheme: timestampedHMAC{header: "Simulator-Signature", tolerance: 5 * time.Minute},
	webhook: fields{
		EventID: "id", Kind: "kind", ItemRef: "item_id", TransactionID: "transaction_id", Reference: "reference",
		Status: "status", Amount: "amount", ReasonCode: "reason_code", OccurredAt: "occurred_at",
	},
	report: fields{
		Kind: "kind", ItemRef: "item_id", TransactionID: "transaction_id", Reference: "reference",
		Status: "status", Amount: "amount", ReasonCode: "reason_code", OccurredAt: "occurred_at",
	},
	kinds:   map[string]Kind{"deposit": KindDeposit, "payout": KindPayout},
	amounts: "dollars", times: time.RFC3339,
	statuses: StatusMap{
		KindDeposit: {
			"PENDING": DepositPending, "SETTLED": DepositSettled, "DECLINED": DepositDeclined, "RETURNED": DepositReturned,
			"CB_OPEN": DepositChargedBack, "CB_WON": ChargebackReversed,
		},
		KindPayout: {"PAYOUT_SENT": PayoutReceived, "PAYOUT_DONE": PayoutPaid, "PAYOUT_FAILED": PayoutFailed},
	}.normalized(),
}

func (m StatusMap) normalized() StatusMap {
	out := StatusMap{}
	for kind, words := range m {
		out[kind] = map[string]Canonical{}
		for word, meaning := range words {
			out[kind][normalizeWord(word)] = meaning
		}
	}
	return out
}
