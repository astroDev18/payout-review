package demo

import (
	"testing"

	"payoutreview/internal/investigation"
)

// Every withdrawal reason has a demo procedure, so the hosted demo never shows "No written
// procedure" beside a reason.
func TestEveryReasonHasADemoProcedure(t *testing.T) {
	for _, info := range investigation.Catalog {
		p, ok := demoProcedures[info.Code]
		if !ok || p.verify == "" || p.where == "" || p.what == "" || p.escalate == "" {
			t.Errorf("no complete demo procedure for %s", info.Code)
		}
	}
}
