package investigation

import "slices"

// The values upstream systems send. Anything else is unknown, and unknown is a stop.

type kycStatus string

const (
	kycVerified kycStatus = "verified"
	kycPending  kycStatus = "pending"
	kycFailed   kycStatus = "failed"
	kycExpired  kycStatus = "expired"
)

type accountStatus string

const (
	accountActive         accountStatus = "active"
	accountOnHold         accountStatus = "on_hold"
	accountSuspended      accountStatus = "suspended"
	accountClosedForFraud accountStatus = "closed_for_fraud"
)

type depositStatus string

const (
	depositSettled     depositStatus = "settled"
	depositPending     depositStatus = "pending"
	depositReversed    depositStatus = "reversed"
	depositChargedBack depositStatus = "charged_back"
)

type betStatus string

const (
	betOpen    betStatus = "open"
	betSettled betStatus = "settled"
	betVoid    betStatus = "void"
)

type ledgerKind string

const (
	ledgerDeposit           ledgerKind = "deposit"
	ledgerStake             ledgerKind = "stake"
	ledgerWinnings          ledgerKind = "winnings"
	ledgerBonusCredit       ledgerKind = "bonus_credit"
	ledgerWithdrawalReserve ledgerKind = "withdrawal_reserve"
	ledgerWithdrawalRelease ledgerKind = "withdrawal_release"
	ledgerAdjustment        ledgerKind = "adjustment"
)

type methodKind string

const (
	methodCard        methodKind = "card"
	methodBankAccount methodKind = "bank_account"
)

type holderType string

const (
	holderIndividual holderType = "individual"
	holderBusiness   holderType = "business"
	holderTrust      holderType = "trust"
)

type bonusStatus string

const (
	bonusActive    bonusStatus = "active"
	bonusCompleted bonusStatus = "completed"
	bonusForfeited bonusStatus = "forfeited"
	bonusExpired   bonusStatus = "expired"
)

type alertStatus string

const (
	alertOpen   alertStatus = "open"
	alertClosed alertStatus = "closed"
)

// known returns raw as a typed value only if it is one of the listed values.
func known[T ~string](raw string, values ...T) (T, bool) {
	value := T(raw)
	return value, slices.Contains(values, value)
}

func parseKyc(raw string) (kycStatus, bool) {
	return known(raw, kycVerified, kycPending, kycFailed, kycExpired)
}

func parseAccount(raw string) (accountStatus, bool) {
	return known(raw, accountActive, accountOnHold, accountSuspended, accountClosedForFraud)
}

func parseDeposit(raw string) (depositStatus, bool) {
	return known(raw, depositSettled, depositPending, depositReversed, depositChargedBack)
}

func parseBet(raw string) (betStatus, bool) {
	return known(raw, betOpen, betSettled, betVoid)
}

func parseLedgerKind(raw string) (ledgerKind, bool) {
	return known(raw, ledgerDeposit, ledgerStake, ledgerWinnings, ledgerBonusCredit,
		ledgerWithdrawalReserve, ledgerWithdrawalRelease, ledgerAdjustment)
}

func parseMethodKind(raw string) (methodKind, bool) {
	return known(raw, methodCard, methodBankAccount)
}

func parseHolderType(raw string) (holderType, bool) {
	return known(raw, holderIndividual, holderBusiness, holderTrust)
}

func parseBonus(raw string) (bonusStatus, bool) {
	return known(raw, bonusActive, bonusCompleted, bonusForfeited, bonusExpired)
}

func parseAlert(raw string) (alertStatus, bool) {
	return known(raw, alertOpen, alertClosed)
}
