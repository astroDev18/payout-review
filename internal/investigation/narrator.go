package investigation

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

// Narrator is the LLM step. It receives a finished Investigation and returns text for the
// reviewer; nothing it returns is read back into a recommendation, a hard stop or a decision.
type Narrator interface {
	Narrate(ctx context.Context, investigation Investigation) (string, error)
}

// TemplateNarrator stands in for the model call with a plain summary of the checks' own reasons.
type TemplateNarrator struct{}

func (TemplateNarrator) Narrate(_ context.Context, investigation Investigation) (string, error) {
	held := 0
	for _, result := range investigation.Results {
		if len(result.Reasons) > 0 {
			held++
		}
	}
	lines := []string{fmt.Sprintf("%d check(s) need attention before this payout can go out:", held)}
	for _, reason := range investigation.Reasons() {
		lines = append(lines, "- "+reason.Message)
	}
	if len(investigation.HardStops()) > 0 {
		lines = append(lines, "Hard stops cannot be overridden; resolve them, then release the hold.")
	} else {
		lines = append(lines, "Each reason can be overridden with a written justification.")
	}
	return strings.Join(lines, "\n"), nil
}

// narrateSafely means a failed or panicking model never blocks review: the reviewer still has
// every reason, just no summary.
func narrateSafely(ctx context.Context, narrator Narrator, investigation Investigation) (narrative *string) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("narrator panicked", "panic", fmt.Sprint(recovered))
			narrative = nil
		}
	}()
	text, err := narrator.Narrate(ctx, investigation)
	if err != nil {
		slog.Error("narrator failed; continuing without a narrative", "error", err)
		return nil
	}
	return &text
}
