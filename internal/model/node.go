// Package model holds the modelled state of a node: its temperature and the
// CPU cap that follows from heat and power. It is a simple model, not physics.
package model

import (
	"math"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
)

// Node is the thermal state of one node.
type Node struct {
	TempC     float64
	Throttled bool
}

// NewNode starts a node at ambient temperature.
func NewNode(h profile.Heat) *Node { return &Node{TempC: h.AmbientC} }

// Step advances the temperature by dt seconds at the given CPU use (0 to 1)
// and updates the throttle state. Throttling starts at ThrottleAtC and ends
// once the node has cooled to ResumeAtC.
func (n *Node) Step(h profile.Heat, util, dt float64) {
	if h.ThrottleAtC == 0 {
		return
	}
	// Exact solution of dT/dt = rise*util - cool*(T - ambient) over dt.
	target := h.AmbientC + h.RiseCPerS*util/h.CoolPerS
	n.TempC = target + (n.TempC-target)*math.Exp(-h.CoolPerS*dt)
	switch {
	case n.TempC >= h.ThrottleAtC:
		n.Throttled = true
	case n.TempC <= h.ResumeAtC:
		n.Throttled = false
	}
}

// CapPct returns the CPU cap for the node: the lower of the power budget and
// the heat throttle.
func (n *Node) CapPct(h profile.Heat, powerBudgetPct float64) float64 {
	if n.Throttled && h.ThrottleAtC != 0 {
		return math.Min(powerBudgetPct, h.ThrottleCapPct)
	}
	return powerBudgetPct
}
