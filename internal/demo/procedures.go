package demo

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/investigation"
	"payoutreview/internal/rules"
	"payoutreview/internal/store"
)

// procedure is a demo SOP for one withdrawal reason: what to verify, where, what to do, and when
// to escalate. Written for the synthetic operator; a real one publishes its own.
type procedure struct{ verify, where, what, escalate string }

var demoProcedures = map[investigation.ReasonCode]procedure{
	investigation.ReasonUnrecognizedState: {"Which record carries the word, and what the operator's system means by it.",
		"The evidence panel on the case: the word, the record, how many other cases carry it.",
		"Hold. Ask the platform team what the word means; once it's handled upstream, re-run the checks. Never approve on a guess.",
		"The word appears on more than 10 cases, or on any payout over $1,000."},
	investigation.ReasonCheckFailedToRun: {"Which check failed and why, in the reason.", "The audit trail and the API logs by trace ID.",
		"Hold and re-run the checks once the cause is fixed.", "It fails again after a re-run."},
	investigation.ReasonKycNotVerified: {"The customer's KYC status in the admin.", "Admin > Customer > Identity; the KYC vendor's portal.",
		"Hold until KYC is verified. Request documents from the case if the vendor needs them.", "KYC was rejected, or the customer has been pending over 14 days."},
	investigation.ReasonAccountOnHold: {"Why the account is on hold, and who placed it.", "Admin > Customer > Notes and flags.",
		"Hold. Release only when the hold's owner lifts it.", "The hold is for fraud, AML or responsible gambling."},
	investigation.ReasonAccountSuspended: {"The suspension reason in the admin.", "Admin > Customer > Status history.",
		"Reject. A suspended account is never paid.", "The customer disputes the suspension."},
	investigation.ReasonAccountClosedForFraud: {"The closure note.", "Admin > Customer > Status history; the fraud team's ticket.",
		"Reject and tell the fraud team.", "Always: Compliance reviews every closed-for-fraud payout attempt."},
	investigation.ReasonDepositPending: {"Which deposit funds the payout, and its processor status.", "The Recent deposits panel; the processor's portal.",
		"Hold until the deposit settles; the checks re-run on its own when the processor reports it.", "Pending over 5 business days."},
	investigation.ReasonDepositReversed: {"The reversed deposit, its amount and reason code.", "Recent deposits; the processor's portal.",
		"Reject, or hold if other settled funds cover the payout and a lead agrees.", "The customer has more than one reversal."},
	investigation.ReasonDepositChargedBack: {"The chargeback, its amount and reason code.", "The processor case linked from the withdrawal.",
		"Reject. Resolve the chargeback case first.", "Always: Compliance reviews chargebacks for SAR."},
	investigation.ReasonWinningsFromUnsettledBet: {"The bet behind the winnings and its settlement.", "The betting back office.",
		"Hold until the bet settles.", "The event finished over 24 hours ago and the bet is still open."},
	investigation.ReasonWinningsWithoutBet: {"Which ledger winnings have no bet.", "The ledger panel; the betting back office.",
		"Hold and ask the platform team to reconcile the ledger.", "More than $500 is unaccounted for."},
	investigation.ReasonBalanceLedgerMismatch: {"The wallet balance against the ledger total.", "The evidence on the check; the wallet's admin.",
		"Hold until finance reconciles the wallet.", "The difference is over $50, or recurs."},
	investigation.ReasonFundsNotReserved: {"That the wallet reserved the amount under this withdrawal's reference.", "The ledger panel; the wallet's admin.",
		"Hold and ask the wallet team to reserve it; re-run the checks after.", "The reserve is still missing after a re-run."},
	investigation.ReasonReservationAmountMismatch: {"The reserved amount against the requested amount.", "The ledger panel.",
		"Hold until the wallet corrects the reserve.", "The difference recurs for this customer."},
	investigation.ReasonReservationReleased: {"Whether the customer cancelled the withdrawal.", "The ledger panel; the wallet's admin.",
		"Reject: the funds are back in the wallet.", "The customer says they didn't cancel."},
	investigation.ReasonInsufficientFunds: {"The balance against the payout.", "The ledger panel.",
		"Reject.", "The balance went negative."},
	investigation.ReasonPayoutMethodNotOwned: {"Whose name and account the payout method is.", "The payment methods panel; the processor's portal.",
		"Reject unless ownership is verified. Request a bank statement from the case.", "The method belongs to another customer on file."},
	investigation.ReasonPayoutMethodNeverDeposited: {"Whether the customer ever deposited with this method.", "The payment methods and deposits panels.",
		"Hold. Pay back to a method they deposited with, or request proof of ownership.", "The amount is over $2,000."},
	investigation.ReasonPayoutMethodNew: {"When the method was added and by which device.", "The payment methods panel; the admin's login history.",
		"Hold for 24 hours or confirm with the customer through a known channel.", "It was added from a new device the same day."},
	investigation.ReasonPayoutNameMismatch: {"The name on the payout method against the account.", "The payment methods panel.",
		"Hold. Accept a known variation (initials, reordering); otherwise request a bank statement.", "The names are clearly different people."},
	investigation.ReasonBusinessAccountUnverified: {"Whether the business account is verified (KYB).", "Admin > Customer > Business.",
		"Hold until KYB is verified.", "The business has no KYB on file at all."},
	investigation.ReasonDepositThenWithdraw: {"Deposit and play before the withdrawal.", "The deposits and bets panels.",
		"Hold and review the play pattern. Approve if there's genuine play.", "Always: Compliance reviews deposit-then-withdraw for SAR."},
	investigation.ReasonLinkedAccounts: {"Which accounts share the device or card, and whether they're the same person.", "The linked accounts on the case.",
		"Hold. Approve if it's a household with separate funds; otherwise escalate.", "Any linked account is restricted, closed or under review."},
	investigation.ReasonWithdrawalAboveLimit: {"The amount against the large-withdrawal limit.", "The case header; the customer's history.",
		"Hold for a second reviewer's look before approving.", "Over 5x the limit."},
	investigation.ReasonRapidWithdrawals: {"How many withdrawals in the window, and their amounts.", "Earlier withdrawals on the case.",
		"Hold and confirm with the customer.", "They follow a new payout method."},
	investigation.ReasonUnusualAmount: {"The amount against the customer's usual.", "Earlier withdrawals on the case.",
		"Hold; approve if a recent win or deposit explains it.", "Nothing on file explains it."},
	investigation.ReasonPossibleStructuring: {"The withdrawals just under the limit, and their timing.", "Earlier withdrawals on the case.",
		"Hold.", "Always: Compliance reviews possible structuring for SAR."},
	investigation.ReasonBonusWageringIncomplete: {"The bonus's wagering requirement and progress.", "Admin > Customer > Bonuses.",
		"Hold until wagering is met, or the customer forfeits the bonus.", "The customer has had several bonuses voided."},
	investigation.ReasonOpenRiskAlert: {"The alert, its kind and severity.", "The Alerts page; the risk system named on the alert.",
		"Hold until the alert is triaged.", "The alert is critical or about responsible gambling."},
	investigation.ReasonProcessorCaseOpen: {"The open chargeback or decline.", "The processor case linked from the withdrawal.",
		"Hold; resolve the processor case first.", "The chargeback came after an earlier payout."},
	investigation.ReasonProcessorStatusUnknown: {"Which word the processor sent, and on how many deposits.", "The status case's evidence panel.",
		"Hold. Ops map the word on the Processors page; every blocked withdrawal re-runs then.", "The word blocks more than 10 withdrawals."},
	investigation.ReasonTradeReviewOpen: {"The open trade review and its reasons.", "Trade reviews, linked from the customer.",
		"Hold until the review is decided.", "The review is escalated and past its SLA."},
}

// SeedProcedures publishes the demo procedure for every withdrawal reason that has none yet, as
// ops, so the hosted demo shows procedures beside each reason. A procedure someone published is
// never replaced.
func SeedProcedures(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	seeded := 0
	err := store.InTx(ctx, pool, func(q *db.Queries) error {
		current, err := rules.CurrentProcedures(ctx, q, "withdrawal")
		if err != nil {
			return err
		}
		zero := int32(0)
		for _, info := range investigation.Catalog {
			p, ok := demoProcedures[info.Code]
			if _, written := current[string(info.Code)]; !ok || written {
				continue
			}
			_, err := rules.PublishProcedure(ctx, q, "ops-admin", time.Now().UTC(), rules.PublishProcedureRequest{
				CaseType: "withdrawal", ReasonCode: string(info.Code), BasedOnVersion: &zero,
				Verify: p.verify, WhereToLook: p.where, WhatToDo: p.what, EscalateWhen: p.escalate,
				Note: "Demo procedure for the synthetic operator; an operator publishes its own SOP here.",
			})
			if err != nil {
				return fmt.Errorf("seed procedure %s: %w", info.Code, err)
			}
			seeded++
		}
		return nil
	})
	return seeded, err
}
