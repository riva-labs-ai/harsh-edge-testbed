package model

import (
	"math"
	"testing"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
)

var heat = profile.Heat{AmbientC: 35, RiseCPerS: 0.05, CoolPerS: 0.001, ThrottleAtC: 80, ResumeAtC: 70, ThrottleCapPct: 50}

func TestHeatsThrottlesAndRecovers(t *testing.T) {
	n := NewNode(heat)
	var throttledAt float64
	for s := 0.0; s < 5000 && !n.Throttled; s++ {
		n.Step(heat, 1, 1)
		throttledAt = s
	}
	if !n.Throttled {
		t.Fatal("never throttled at full load; equilibrium is 85C")
	}
	// Analytic time to reach 80C from 35C toward 85C: ln(50/5)/0.001.
	if want := math.Log(10) / 0.001; math.Abs(throttledAt-want) > 5 {
		t.Errorf("throttled after %vs, want about %.0fs", throttledAt, want)
	}
	if got := n.CapPct(heat, 100); got != 50 {
		t.Errorf("cap while throttled = %v", got)
	}
	if got := n.CapPct(heat, 30); got != 30 {
		t.Errorf("power budget below heat cap should win, got %v", got)
	}
	// At the throttled load the equilibrium is 60C, so it cools and resumes.
	for s := 0; s < 5000 && n.Throttled; s++ {
		n.Step(heat, 0.5, 1)
	}
	if n.Throttled || n.TempC > heat.ResumeAtC {
		t.Errorf("did not resume: %+v", n)
	}
	if got := n.CapPct(heat, 100); got != 100 {
		t.Errorf("cap after resume = %v", got)
	}
}

func TestStepSizeIndependent(t *testing.T) {
	a, b := NewNode(heat), NewNode(heat)
	for i := 0; i < 600; i++ {
		a.Step(heat, 0.7, 1)
	}
	for i := 0; i < 60; i++ {
		b.Step(heat, 0.7, 10)
	}
	if math.Abs(a.TempC-b.TempC) > 1e-9 {
		t.Errorf("1s steps gave %v, 10s steps gave %v", a.TempC, b.TempC)
	}
}

func TestDisabledModel(t *testing.T) {
	n := NewNode(profile.Heat{})
	n.Step(profile.Heat{}, 1, 1000)
	if n.Throttled || n.CapPct(profile.Heat{}, 80) != 80 {
		t.Error("a disabled heat model must not throttle")
	}
}
