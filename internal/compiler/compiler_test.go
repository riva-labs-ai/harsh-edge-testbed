package compiler

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
)

func load(t *testing.T, name string) *profile.Profile {
	t.Helper()
	p, err := profile.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func compile(t *testing.T, p *profile.Profile, nodes int, d float64) *Timeline {
	t.Helper()
	tl, err := Compile(p, NodeNames(nodes), d)
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

func TestDeterministic(t *testing.T) {
	for _, name := range profile.Builtin() {
		a, _ := json.Marshal(compile(t, load(t, name), 3, 86400))
		b, _ := json.Marshal(compile(t, load(t, name), 3, 86400))
		if string(a) != string(b) {
			t.Errorf("%s: two compiles differ", name)
		}
	}
}

func TestSeedChangesTimeline(t *testing.T) {
	p := load(t, "drone-fleet")
	a, _ := json.Marshal(compile(t, p, 3, 7200).Events)
	p.Seed = 43
	b, _ := json.Marshal(compile(t, p, 3, 7200).Events)
	if string(a) == string(b) {
		t.Error("a different seed gave the same events")
	}
}

// The at-risk fault is a fleet-wide guarantee and is tested on its own, so it
// is switched off here.
func TestAddingNodeKeepsExistingNodes(t *testing.T) {
	p := load(t, "drone-fleet")
	p.Model.UpdateAtRisk = false
	p.Model.UpdatesPerDay = 24
	pick := func(tl *Timeline) []Event {
		var out []Event
		for _, e := range tl.Events {
			if e.Node == "node-1" || e.Node == "node-2" {
				out = append(out, e)
			}
		}
		return out
	}
	a, _ := json.Marshal(pick(compile(t, p, 2, 7200)))
	b, _ := json.Marshal(pick(compile(t, p, 5, 7200)))
	if string(a) != string(b) {
		t.Error("adding nodes changed the events of existing nodes")
	}
}

func TestEventsInBoundsAndSorted(t *testing.T) {
	for _, name := range profile.Builtin() {
		p := load(t, name)
		p.TimeScale = 10
		tl := compile(t, p, 4, 86400)
		if tl.RunDurationS != 8640 {
			t.Fatalf("%s: run duration %v", name, tl.RunDurationS)
		}
		if len(tl.Events) == 0 {
			t.Fatalf("%s: no events in a day", name)
		}
		prev := -1.0
		for _, e := range tl.Events {
			if e.T < prev {
				t.Fatalf("%s: events not sorted", name)
			}
			prev = e.T
			if e.T < 0 || e.End() > tl.RunDurationS+0.002 || e.Dur < 0 {
				t.Fatalf("%s: event out of bounds: %+v", name, e)
			}
			if IsInstant(e.Kind) != (e.Dur == 0) {
				t.Fatalf("%s: %s with duration %v", name, e.Kind, e.Dur)
			}
		}
	}
}

func TestLinkDownIntervalsDoNotOverlapPerNode(t *testing.T) {
	for _, name := range profile.Builtin() {
		tl := compile(t, load(t, name), 3, 3*86400)
		lastEnd := map[string]float64{}
		for _, e := range tl.Events {
			if e.Kind != LinkDown {
				continue
			}
			if e.T < lastEnd[e.Node] {
				t.Fatalf("%s: overlapping link_down on %s at %v", name, e.Node, e.T)
			}
			lastEnd[e.Node] = e.End()
		}
	}
}

// Over a long run the link-up share for the windows mode should match
// window_s / period_s, and event rates should match the profile.
func TestLongRunStatistics(t *testing.T) {
	p := load(t, "orbit-leo")
	const d = 400 * 5700.0
	tl := compile(t, p, 1, d)
	var down, flips float64
	for _, e := range tl.Events {
		switch e.Kind {
		case LinkDown:
			down += e.Dur
		case BitFlip, ModelFileFlip:
			flips++
		}
	}
	up := 1 - down/d
	want := p.Link.WindowS / p.Link.PeriodS
	if math.Abs(up-want) > 0.005 {
		t.Errorf("link-up share %.4f, want about %.4f", up, want)
	}
	wantFlips := p.Corruption.BitFlipsPerNodeHour * d / 3600
	if math.Abs(flips-wantFlips) > 4*math.Sqrt(wantFlips) {
		t.Errorf("bit flips %v, want about %v", flips, wantFlips)
	}
}

func TestFleetOutageHitsEveryNodeAtOnce(t *testing.T) {
	p := load(t, "drone-fleet")
	p.Link.MeanUpS = 1e12 // leave only fleet outages
	tl := compile(t, p, 3, 36000)
	starts := map[float64]int{}
	for _, e := range tl.Events {
		if e.Kind == LinkDown {
			starts[e.T]++
		}
	}
	if len(starts) == 0 {
		t.Fatal("no fleet outages")
	}
	for at, n := range starts {
		if n != 3 {
			t.Errorf("outage at %v hit %d of 3 nodes", at, n)
		}
	}
}

func TestRejectsBadInput(t *testing.T) {
	p := load(t, "orbit-leo")
	if _, err := Compile(p, nil, 100); err == nil {
		t.Error("want error for no nodes")
	}
	if _, err := Compile(p, []string{"a", "a"}, 100); err == nil {
		t.Error("want error for duplicate nodes")
	}
	if _, err := Compile(p, []string{"a"}, 0); err == nil {
		t.Error("want error for zero duration")
	}
}
