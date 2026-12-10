package processor

import "context"

// Cascade exposes the re-run for the test that it runs once per trigger.
func (e Env) Cascade(ctx context.Context, customerID, trigger string) (int, error) {
	return e.cascade(ctx, customerID, trigger)
}
