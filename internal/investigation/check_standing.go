package investigation

import "fmt"

// accountStanding is check 1: KYC-verified, not suspended, not on hold. Every failure is a hard
// stop, because another team set it and a payout reviewer must not overrule them.
func accountStanding(c CustomerContext, _ Candidate, _ Policy) CheckResult {
	customer := c.Customer
	var reasons []Reason

	kyc, ok := parseKyc(customer.KycStatus)
	switch {
	case !ok:
		reasons = append(reasons, unrecognized("KYC status", "kyc status", "customer:"+customer.ID, customer.KycStatus))
	case kyc != kycVerified:
		reasons = append(reasons, hardHold(ReasonKycNotVerified,
			fmt.Sprintf("KYC is %s; payouts need a verified customer.", kyc)))
	}

	account, ok := parseAccount(customer.AccountStatus)
	switch {
	case !ok:
		reasons = append(reasons, unrecognized("Account status", "account status", "customer:"+customer.ID, customer.AccountStatus))
	case account == accountClosedForFraud:
		reasons = append(reasons, reject(ReasonAccountClosedForFraud, "The account was closed for fraud."))
	case account == accountSuspended:
		reasons = append(reasons, hardHold(ReasonAccountSuspended, "The account is suspended."))
	case account == accountOnHold:
		reasons = append(reasons, hardHold(ReasonAccountOnHold, "The account is on hold."))
	}

	return newResult(CheckAccountStanding, reasons, Evidence{
		"kyc_status":     customer.KycStatus,
		"account_status": customer.AccountStatus,
	})
}
