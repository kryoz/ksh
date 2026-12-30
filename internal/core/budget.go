package core

import (
	"context"
	"sync/atomic"
)

// Budget is a counter of model calls shared with a run that must stop on its
// own: a research child gets one, and the code that built it reads the count
// back to say how much of the budget the run spent. The counter is atomic
// because the run increments it on its own goroutine.
type Budget struct {
	// Limit bounds the model calls, 0 means unlimited.
	Limit int

	used atomic.Int64
}

// Used returns how many model calls have been made.
func (b *Budget) Used() int {
	if b == nil {
		return 0
	}

	return int(b.used.Load())
}

// add counts one model call.
func (b *Budget) add() {
	if b == nil {
		return
	}

	b.used.Add(1)
}

// Exhausted reports whether the limit is reached.
func (b *Budget) Exhausted() bool {
	if b == nil {
		return false
	}

	return b.Limit > 0 && int(b.used.Load()) >= b.Limit
}

// budgetKey is the context key a budget travels under.
type budgetKey struct{}

// WithBudget returns a context carrying the budget, and a cancel function that
// stops the run when the budget is spent: the run ends at the next turn
// boundary and keeps what it collected.
func WithBudget(ctx context.Context, budget *Budget) (context.Context, context.CancelFunc) {
	return context.WithCancel(context.WithValue(ctx, budgetKey{}, budget))
}

// BudgetFrom returns the budget a run carries, nil when it carries none.
func BudgetFrom(ctx context.Context) *Budget {
	budget, _ := ctx.Value(budgetKey{}).(*Budget)

	return budget
}
