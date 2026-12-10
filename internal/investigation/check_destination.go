package investigation

import "fmt"

// payoutDestination is check 5: the money goes back to a card or account this customer owns
// and has deposited from. A brand-new method is a red flag.
func payoutDestination(c CustomerContext, w Candidate, p Policy) CheckResult {
	method := c.PayoutMethod
	var reasons []Reason
	if method.CustomerID != c.Customer.ID {
		reasons = append(reasons, hardHold(ReasonPayoutMethodNotOwned,
			fmt.Sprintf("Payout method %s belongs to another customer.", method.ID)))
	}
	if _, ok := parseMethodKind(method.Kind); !ok {
		reasons = append(reasons, unrecognized("Payout method "+method.ID+" kind", "payout method kind", "payment_method:"+method.ID, method.Kind))
	}

	depositedFrom := false
	for _, deposit := range c.Deposits {
		if deposit.PaymentMethodID == method.ID && deposit.Status == string(depositSettled) {
			depositedFrom = true
			break
		}
	}
	if !depositedFrom {
		reasons = append(reasons, hold(ReasonPayoutMethodNeverDeposited,
			fmt.Sprintf("This customer has never made a settled deposit from payout method %s.", method.ID)))
	}

	age := w.RequestedAt.Sub(method.CreatedAt)
	if age < p.NewMethodAge {
		reasons = append(reasons, hold(
			ReasonPayoutMethodNew,
			fmt.Sprintf(
				"Payout method %s was added %d day(s) before this request.",
				method.ID,
				int(age.Hours()/24),
			),
		))
	}

	return newResult(CheckPayoutDestination, reasons, Evidence{
		"payout_method_id":  method.ID,
		"kind":              method.Kind,
		"owner_customer_id": method.CustomerID,
		"deposited_from":    depositedFrom,
		"added_at":          method.CreatedAt,
	})
}

// nameMatch is check 6: the payout name matches the account holder. A business or trust account
// is legitimate on a withdrawal, so a mismatch there holds for a human to confirm ownership,
// never rejects; verified ownership passes.
func nameMatch(c CustomerContext, _ Candidate, _ Policy) CheckResult {
	method := c.PayoutMethod
	holder := c.Customer.FullName
	var reasons []Reason
	kind, ok := parseHolderType(method.HolderType)
	switch {
	case !ok:
		reasons = append(reasons, unrecognized("Payout method "+method.ID+" holder type", "payout method holder type", "payment_method:"+method.ID, method.HolderType))
	case namesMatch(method.HolderName, holder):
		// Same person, whatever the account type.
	case kind == holderIndividual:
		reasons = append(reasons, hold(ReasonPayoutNameMismatch, fmt.Sprintf(
			"The payout method is in the name %q, not the account holder %q.", method.HolderName, holder)))
	case !method.OwnershipVerified:
		reasons = append(reasons, hold(ReasonBusinessAccountUnverified, fmt.Sprintf(
			"Payout goes to %s account %q; confirm %q is its beneficial owner.",
			kind,
			method.HolderName,
			holder,
		)))
	}

	return newResult(CheckNameMatch, reasons, Evidence{
		"account_holder":     holder,
		"payout_holder":      method.HolderName,
		"holder_type":        method.HolderType,
		"ownership_verified": method.OwnershipVerified,
	})
}
