package alerts

import (
	"context"
	"slices"
	"strings"

	"payoutreview/internal/db"
	"payoutreview/internal/investigation"
	"payoutreview/internal/mutation"
	"payoutreview/internal/store"
)

// Each fact is computed from the data on file by plain queries, and is either an answer or
// "not available" with what's missing. Missing data is never presented as a clean answer: no
// address on file is not "no other accounts".
const (
	NotAvailable = "not_available"
	Yes          = "yes"
	No           = "no"
	Match        = "match"
	Mismatch     = "mismatch"
)

// Enrichment is what an alert case shows about its customer.
type Enrichment struct {
	SharedAddress    SharedAddressFact `json:"shared_address"`
	MultipleAccounts MultipleFact      `json:"multiple_accounts"`
	NameOnPayment    NameFact          `json:"name_on_payment"`
}

// SharedAddressFact is how many accounts, this one included, are at the customer's address.
type SharedAddressFact struct {
	State       string   `json:"state"` // "computed" or "not_available"
	Accounts    *int64   `json:"accounts"`
	CustomerIDs []string `json:"customer_ids"`
	Missing     *string  `json:"missing"`
}

// MultipleFact says whether the customer holds other accounts: shared address, device or card.
type MultipleFact struct {
	Answer  string   `json:"answer"` // yes, no or not_available
	Via     []string `json:"via"`    // address, device, payment_method
	Linked  []string `json:"linked_customer_ids"`
	Missing []string `json:"missing"`
}

// NameFact is the name on each payment method against the name on the account.
type NameFact struct {
	Answer      string       `json:"answer"` // match, mismatch or not_available
	AccountName *string      `json:"account_name"`
	Methods     []MethodName `json:"methods"`
	Missing     *string      `json:"missing"`
}

type MethodName struct {
	ID         string `json:"id"`
	HolderName string `json:"holder_name"`
	Matches    *bool  `json:"matches"` // Null when the holder name is blank.
}

func missing(why string) *string { return &why }

// Enrich computes the facts for the customer an alert is about. A customer not ingested yet
// has no facts: every one is "not available", saying so.
func Enrich(ctx context.Context, q *db.Queries, customerID *string) (Enrichment, error) {
	if customerID == nil {
		why := "The customer isn't on file yet."
		return Enrichment{
			SharedAddress:    SharedAddressFact{State: NotAvailable, Missing: &why, CustomerIDs: []string{}},
			MultipleAccounts: MultipleFact{Answer: NotAvailable, Via: []string{}, Linked: []string{}, Missing: []string{"customer"}},
			NameOnPayment:    NameFact{Answer: NotAvailable, Methods: []MethodName{}, Missing: &why},
		}, nil
	}
	customer, err := store.Optional(q.GetCustomer(ctx, *customerID))
	if err != nil {
		return Enrichment{}, err
	}
	if customer == nil {
		return Enrich(ctx, q, nil)
	}
	address, err := sharedAddress(ctx, q, *customer)
	if err != nil {
		return Enrichment{}, err
	}
	methods, err := q.ListPaymentMethods(ctx, customer.ID)
	if err != nil {
		return Enrichment{}, err
	}
	multiple, err := multipleAccounts(ctx, q, *customer, address, len(methods))
	if err != nil {
		return Enrichment{}, err
	}
	return Enrichment{SharedAddress: address, MultipleAccounts: multiple, NameOnPayment: names(*customer, methods)}, nil
}

func sharedAddress(ctx context.Context, q *db.Queries, c db.Customer) (SharedAddressFact, error) {
	if c.AddressKey == nil {
		return SharedAddressFact{State: NotAvailable, Missing: missing("No address on file for this customer."), CustomerIDs: []string{}}, nil
	}
	count, err := q.CountCustomersAtAddress(ctx, c.AddressKey)
	if err != nil {
		return SharedAddressFact{}, err
	}
	ids, err := q.CustomersAtAddress(ctx, c.AddressKey)
	if err != nil {
		return SharedAddressFact{}, err
	}
	return SharedAddressFact{State: "computed", Accounts: &count, CustomerIDs: ids}, nil
}

// multipleAccounts is "yes" on any link found. It's "no" only when every signal is on file
// (an address, a device and a payment method) and none links to anyone; otherwise it's "not
// available", naming what's missing.
func multipleAccounts(ctx context.Context, q *db.Queries, c db.Customer, address SharedAddressFact, methods int) (MultipleFact, error) {
	fact := MultipleFact{Via: []string{}, Linked: []string{}, Missing: []string{}}
	linked := map[string]bool{}
	if address.State == NotAvailable {
		fact.Missing = append(fact.Missing, "address")
	} else if *address.Accounts > 1 {
		fact.Via = append(fact.Via, "address")
		for _, id := range address.CustomerIDs {
			if id != c.ID {
				linked[id] = true
			}
		}
	}
	devices, err := q.ListDevices(ctx, c.ID)
	if err != nil {
		return MultipleFact{}, err
	}
	if len(devices) == 0 {
		fact.Missing = append(fact.Missing, "device")
	}
	shared, err := q.SharedDevices(ctx, c.ID)
	if err != nil {
		return MultipleFact{}, err
	}
	if len(shared) > 0 {
		fact.Via = append(fact.Via, "device")
		for _, d := range shared {
			linked[d.CustomerID] = true
		}
	}
	if methods == 0 {
		fact.Missing = append(fact.Missing, "payment_method")
	}
	cards, err := q.SharedPaymentMethods(ctx, db.SharedPaymentMethodsParams{CustomerID: c.ID, PayoutFingerprint: ""})
	if err != nil {
		return MultipleFact{}, err
	}
	if len(cards) > 0 {
		fact.Via = append(fact.Via, "payment_method")
		for _, m := range cards {
			linked[m.CustomerID] = true
		}
	}
	for id := range linked {
		fact.Linked = append(fact.Linked, id)
	}
	slices.Sort(fact.Linked)
	switch {
	case len(fact.Linked) > 0:
		fact.Answer = Yes
	case len(fact.Missing) == 0 || mutation.On("not_available_as_no"): // Eval break: unknown shown as no.
		fact.Answer = No
	default:
		fact.Answer = NotAvailable
	}
	return fact, nil
}

// names compares each payment method's holder with the account. Any mismatch is a mismatch; a
// match needs every method's holder name on file.
func names(c db.Customer, methods []db.PaymentMethod) NameFact {
	fact := NameFact{AccountName: &c.FullName, Methods: []MethodName{}}
	if len(methods) == 0 {
		fact.Answer, fact.Missing = NotAvailable, missing("No payment method on file.")
		return fact
	}
	if strings.TrimSpace(c.FullName) == "" {
		fact.Answer, fact.Missing = NotAvailable, missing("No name on the account.")
		return fact
	}
	blank, mismatched := false, false
	for _, m := range methods {
		entry := MethodName{ID: m.ID, HolderName: m.HolderName}
		if strings.TrimSpace(m.HolderName) == "" {
			blank = true
		} else {
			matches := investigation.NamesMatch(m.HolderName, c.FullName)
			entry.Matches = &matches
			mismatched = mismatched || !matches
		}
		fact.Methods = append(fact.Methods, entry)
	}
	switch {
	case mismatched:
		fact.Answer = Mismatch
	case blank:
		fact.Answer, fact.Missing = NotAvailable, missing("A payment method has no holder name on file.")
	default:
		fact.Answer = Match
	}
	return fact
}
