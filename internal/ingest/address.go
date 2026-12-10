package ingest

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
)

// Address is the customer's physical address as the operator holds it. Alert enrichment counts
// the accounts at one address; without it, that fact is "not available", never "no".
type Address struct {
	Line1      string  `json:"line1"`
	Line2      *string `json:"line2,omitempty"`
	City       string  `json:"city"`
	Region     *string `json:"region,omitempty"`
	PostalCode string  `json:"postal_code"`
	Country    string  `json:"country"` // ISO 3166-1 alpha-2, e.g. "US".
}

var (
	countryCode = regexp.MustCompile(`^[A-Z]{2}$`)
	notWordish  = regexp.MustCompile(`[^a-z0-9]+`)
)

func (a Address) problems(p *problems) {
	p.text("address.line1", a.Line1, 200)
	p.text("address.city", a.City, 100)
	p.text("address.postal_code", a.PostalCode, 20)
	if !countryCode.MatchString(a.Country) {
		p.add("address.country", "invalid_country", "Two capital letters, ISO 3166-1, e.g. US.")
	}
	if a.Line2 != nil && len(*a.Line2) > 200 {
		p.add("address.line2", "too_long", "At most 200 characters.")
	}
	if a.Region != nil && len(*a.Region) > 100 {
		p.add("address.region", "too_long", "At most 100 characters.")
	}
}

// Key is the address reduced so the same place compares equal whatever the punctuation, case
// or spacing: "12 High St., Apt 4" and "12 high st apt 4" match. It doesn't expand
// abbreviations ("St" vs "Street"), so it can miss a match but never invents one.
func (a Address) Key() string {
	part := func(s string) string { return strings.Trim(notWordish.ReplaceAllString(strings.ToLower(s), " "), " ") }
	line2 := ""
	if a.Line2 != nil {
		line2 = part(*a.Line2)
	}
	key := strings.Join([]string{a.Country, part(a.PostalCode), part(a.City), part(a.Line1), line2}, "|")
	if len(key) > 400 {
		key = key[:400]
	}
	return key
}

// writeAddress stores the address and its key. A snapshot without one leaves the stored
// address alone: the operator may send it only some of the time.
func writeAddress(ctx context.Context, q *db.Queries, customerID string, a *Address) error {
	if a == nil {
		return nil
	}
	encoded, err := json.Marshal(a)
	if err != nil {
		return err
	}
	key := a.Key()
	return q.SetCustomerAddress(ctx, db.SetCustomerAddressParams{ID: customerID, Address: encoded, AddressKey: &key})
}

// linkAlerts attaches alert cases that arrived before the customer did, naming them by the
// operator's customer ID. Each link is audited on its case.
func linkAlerts(ctx context.Context, q *db.Queries, actor lifecycle.Actor, customerID string) (int, error) {
	linked, err := q.LinkAlertCasesToCustomer(ctx, &customerID)
	if err != nil {
		return 0, err
	}
	for _, id := range linked {
		err := lifecycle.Record(ctx, q, id, actor, domain.ActionCustomerLinked, map[string]any{"customer_id": customerID})
		if err != nil {
			return 0, err
		}
	}
	return len(linked), nil
}
