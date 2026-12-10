package investigation

import "time"

// Policy holds every threshold Risk Ops can change. Bump Version with any change: each
// recommendation records the version it was made under.
type Policy struct {
	Version string
	// Deposit-then-withdraw: a deposit this recent, with little staked since, is a laundering signal.
	QuickTurnaround    time.Duration
	MinTurnoverPercent int64
	// Payout destination.
	NewMethodAge time.Duration
	// Velocity.
	LargeWithdrawalCents       int64
	RapidWindow                time.Duration
	MaxWithdrawalsPerWindow    int
	UnusualAmountMultiple      int64
	MinHistoryForTypicalAmount int
	// Structuring: several withdrawals just under the large-withdrawal limit.
	StructuringWindow       time.Duration
	StructuringFloorPercent int64
	StructuringCount        int
	// Operations.
	QueueOverdueAfter      time.Duration
	ClaimStaleAfter        time.Duration
	ProviderAckTimeout     time.Duration
	ProviderConfirmTimeout time.Duration
}

func BuiltInPolicy() Policy {
	return Policy{
		Version:                    "2026-11-25.1",
		QuickTurnaround:            72 * time.Hour,
		MinTurnoverPercent:         50,
		NewMethodAge:               7 * 24 * time.Hour,
		LargeWithdrawalCents:       10_000_00,
		RapidWindow:                24 * time.Hour,
		MaxWithdrawalsPerWindow:    3,
		UnusualAmountMultiple:      3,
		MinHistoryForTypicalAmount: 3,
		StructuringWindow:          7 * 24 * time.Hour,
		StructuringFloorPercent:    90,
		StructuringCount:           3,
		QueueOverdueAfter:          2 * time.Hour,
		ClaimStaleAfter:            4 * time.Hour,
		ProviderAckTimeout:         30 * time.Minute,
		ProviderConfirmTimeout:     24 * time.Hour,
	}
}
