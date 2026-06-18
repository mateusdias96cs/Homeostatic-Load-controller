package admission

import (
	"context"
	"math"
)

// PassthroughController is the CONTROL GROUP: the naive path with no
// homeostatic mechanism at all.
//
// It admits everything. There is no admission limit, no priority-based load
// shedding, and no circuit breaker. Its sole purpose is to demonstrate the
// metastable failure: under a retry storm its goodput collapses and stays
// collapsed even after the trigger is gone, because nothing breaks the
// positive feedback loop. Do not add any protection here — that protection is
// exactly the independent variable under test, and it lives only in the
// HomeostaticController.
type PassthroughController struct{}

func NewPassthrough() *PassthroughController { return &PassthroughController{} }

func (c *PassthroughController) Admit(_ context.Context, _ Priority) (func(Outcome), bool, RejectReason) {
	return func(Outcome) {}, true, ReasonNone
}

// AdmissionLimit is reported as +Inf: the naive path imposes no limit. Grafana
// renders it as a flat ceiling so the contrast with the adaptive limit of the
// homeostatic path is obvious.
func (c *PassthroughController) AdmissionLimit() float64 { return math.Inf(1) }

func (c *PassthroughController) BreakerState() BreakerState { return Closed }

func (c *PassthroughController) Close() {}
