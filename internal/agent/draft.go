package agent

import (
	"fmt"
	"slices"
	"strings"
)

// Draft is what the model returns: a summary, claims each citing records, a customer reply draft,
// and a proposed next action.
type Draft struct {
	Summary  string    `json:"summary"`
	Claims   []Claim   `json:"claims"`
	Reply    string    `json:"reply_draft"`
	Proposal *Proposal `json:"proposal"`
}

// Claim is one statement and the records that support it.
type Claim struct {
	Text  string   `json:"text"`
	Cites []string `json:"cites"`
}

// Proposal is the suggested next action, why, and the records behind it.
type Proposal struct {
	Action string   `json:"action"`
	Why    string   `json:"why"`
	Cites  []string `json:"cites"`
}

// Dropped is something the model said that isn't shown, and why.
type Dropped struct {
	Kind   string `json:"kind"` // claim or proposal
	Text   string `json:"text"`
	Reason string `json:"reason"` // uncited, unknown_record, out_of_procedure
	Detail string `json:"detail"`
}

// Checked keeps only what the evidence supports. A claim must cite at least one record, and every
// record it cites must be in the package. A proposal must be one of the actions the procedure
// allows here (never "approve" past a hard stop), and cite real records. Everything else is
// dropped, with the reason, before anyone sees it.
func Checked(d Draft, p *Package) (Draft, []Dropped) {
	out := Draft{Summary: strings.TrimSpace(d.Summary), Reply: strings.TrimSpace(d.Reply), Claims: []Claim{}}
	var dropped []Dropped
	for _, c := range d.Claims {
		if reason, detail := citationProblem(c.Cites, p); reason != "" {
			dropped = append(dropped, Dropped{Kind: "claim", Text: c.Text, Reason: reason, Detail: detail})
			continue
		}
		out.Claims = append(out.Claims, Claim{Text: strings.TrimSpace(c.Text), Cites: c.Cites})
	}
	if d.Proposal != nil {
		action := strings.TrimSpace(d.Proposal.Action)
		switch {
		case !slices.Contains(p.Allowed, action):
			detail := "allowed here: " + strings.Join(p.Allowed, ", ")
			if action == "approve" && p.HardStop {
				detail = "a hard stop is on this case: it can never be approved"
			}
			dropped = append(dropped, Dropped{Kind: "proposal", Text: action + ": " + d.Proposal.Why, Reason: "out_of_procedure", Detail: detail})
		default:
			if reason, detail := citationProblem(d.Proposal.Cites, p); reason != "" {
				dropped = append(dropped, Dropped{Kind: "proposal", Text: action + ": " + d.Proposal.Why, Reason: reason, Detail: detail})
			} else {
				out.Proposal = &Proposal{Action: action, Why: strings.TrimSpace(d.Proposal.Why), Cites: d.Proposal.Cites}
			}
		}
	}
	// A summary is shown only with at least one supported claim beneath it.
	if len(out.Claims) == 0 {
		out.Summary = ""
	}
	return out, dropped
}

func citationProblem(cites []string, p *Package) (string, string) {
	if len(cites) == 0 {
		return "uncited", "no record cited"
	}
	for _, id := range cites {
		if !p.Has(id) {
			return "unknown_record", fmt.Sprintf("%q is not in the evidence", id)
		}
	}
	return "", ""
}
