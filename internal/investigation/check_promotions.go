package investigation

import "fmt"

// bonusWagering is check 10: an active bonus must have met its wagering requirement.
func bonusWagering(c CustomerContext, _ Candidate, _ Policy) CheckResult {
	var reasons []Reason
	var bonuses []map[string]any
	for _, bonus := range c.Bonuses {
		bonuses = append(bonuses, map[string]any{
			"id":             bonus.ID,
			"status":         bonus.Status,
			"wagered_cents":  bonus.WageredCents,
			"required_cents": bonus.WageringRequiredCents,
		})
		status, ok := parseBonus(bonus.Status)
		switch {
		case !ok:
			reasons = append(reasons, unrecognized("Bonus "+bonus.ID+" status", "bonus status", "bonus:"+bonus.ID, bonus.Status))
		case status == bonusActive && bonus.WageredCents < bonus.WageringRequiredCents:
			reasons = append(reasons, hold(ReasonBonusWageringIncomplete, fmt.Sprintf(
				"Bonus %s: %s of %s required wagering is done.",
				bonus.ID, usd(bonus.WageredCents), usd(bonus.WageringRequiredCents))))
		}
	}
	return newResult(CheckBonusWagering, reasons, Evidence{"bonuses": bonuses})
}

// riskAlerts is an added check: an open alert from another risk system means someone is
// already looking at this customer.
func riskAlerts(c CustomerContext, _ Candidate, _ Policy) CheckResult {
	var reasons []Reason
	var alerts []map[string]any
	for _, alert := range c.Alerts {
		alerts = append(alerts, map[string]any{"id": alert.ID, "kind": alert.Kind, "status": alert.Status})
		status, ok := parseAlert(alert.Status)
		switch {
		case !ok:
			reasons = append(reasons, unrecognized("Risk alert "+alert.ID+" status", "risk alert status", "risk_alert:"+alert.ID, alert.Status))
		case status == alertOpen:
			reasons = append(reasons, hold(ReasonOpenRiskAlert, fmt.Sprintf(
				"Open %s alert %s, raised %s.", alert.Kind, alert.ID, dateOf(alert.CreatedAt))))
		}
	}
	// An alert case still open in triage holds the payout until a person closes it.
	cases := []AlertCase{}
	for _, a := range c.AlertCases {
		cases = append(cases, a)
		kind := a.Kind
		if !a.Recognised {
			kind = "unrecognised (" + a.Kind + ")"
		}
		reasons = append(reasons, hold(ReasonOpenRiskAlert, fmt.Sprintf(
			"Open %s alert case %s (%s severity), raised %s.", kind, a.CaseID[:8], a.Severity, dateOf(a.OpenedAt))))
	}
	return newResult(CheckRiskAlerts, reasons, Evidence{"alerts": alerts, "alert_cases": cases})
}
