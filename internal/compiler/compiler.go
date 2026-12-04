// Package compiler turns a profile and a duration into a timeline of fault
// events. It is a pure function: the same profile, seed, node list and
// duration always give the same timeline.
package compiler

import (
	"fmt"
	"math"
	"sort"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/rng"
)

// Event kinds.
const (
	LinkDown = "link_down" // no connectivity for the duration
	PowerLow = "power_low" // compute budget reduced to params["budget_pct"]
	PowerCut = "power_cut" // node off without warning, then back
	Reboot   = "reboot"    // node restarts, down for the duration
	BitFlip  = "bit_flip"  // one corrupted bit in stored data, instant

	// ModelFileFlip is one corrupted bit in the model file, instant. These are
	// bit-flip arrivals redirected by corruption.model_file_share_pct.
	ModelFileFlip = "model_file_flip"
	// ModelPublished marks the moment a new model version becomes available,
	// instant. It is not a fault. See model.go for its params.
	ModelPublished = "model_published"
)

// IsInstant reports whether events of the kind happen at one moment and have
// no duration.
func IsInstant(kind string) bool {
	return kind == BitFlip || kind == ModelFileFlip || kind == ModelPublished
}

// Event is one fault on one node. Times are run-clock seconds from the start
// of the run, after time scaling.
type Event struct {
	T      float64            `json:"t_s"`
	Dur    float64            `json:"duration_s"`
	Node   string             `json:"node"`
	Kind   string             `json:"kind"`
	Params map[string]float64 `json:"params,omitempty"`
}

// End returns the time the event stops.
func (e Event) End() float64 { return e.T + e.Dur }

// Timeline is the full schedule for a run.
type Timeline struct {
	Profile         string   `json:"profile"`
	Seed            uint64   `json:"seed"`
	TimeScale       float64  `json:"time_scale"`
	EnvDurationS    float64  `json:"env_duration_s"` // length in the modelled environment
	RunDurationS    float64  `json:"run_duration_s"` // length on the run clock
	Nodes           []string `json:"nodes"`
	NormalBudgetPct float64  `json:"normal_budget_pct"`
	// LinkUp is the link quality while connected. Heat rates are already
	// converted to run-clock seconds.
	LinkUp profile.LinkQuality `json:"link_up"`
	Heat   profile.Heat        `json:"heat"`
	// Model is a copy of the profile's model section, nil when it has none.
	Model *profile.Model `json:"model,omitempty"`
	// ModelDownloadS is the link-up time one model download needs, in
	// run-clock seconds. It does not shrink with the time scale.
	ModelDownloadS float64 `json:"model_download_s,omitempty"`
	Events         []Event `json:"events"`
}

type interval struct{ start, end float64 }

// Compile builds the timeline. envDurationS is the length of the modelled
// period in environment seconds; the run lasts envDurationS / time_scale.
func Compile(p *profile.Profile, nodes []string, envDurationS float64) (*Timeline, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if envDurationS <= 0 {
		return nil, fmt.Errorf("duration must be above 0")
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("at least one node is required")
	}
	seen := map[string]bool{}
	for _, n := range nodes {
		if n == "" || seen[n] {
			return nil, fmt.Errorf("node names must be unique and non-empty")
		}
		seen[n] = true
	}
	d, scale := envDurationS, p.TimeScale
	tl := &Timeline{
		Profile: p.Name, Seed: p.Seed, TimeScale: scale,
		EnvDurationS: d, RunDurationS: round(d / scale),
		Nodes: append([]string(nil), nodes...), NormalBudgetPct: p.Power.NormalBudgetPct,
		LinkUp: p.Link.Up, Heat: p.Heat,
	}
	tl.Heat.RiseCPerS *= scale
	tl.Heat.CoolPerS *= scale

	add := func(node, kind string, iv interval, params map[string]float64) {
		iv.start, iv.end = math.Max(iv.start, 0), math.Min(iv.end, d)
		if iv.end < iv.start || (iv.end == iv.start && !IsInstant(kind)) {
			return
		}
		tl.Events = append(tl.Events, Event{
			T: round(iv.start / scale), Dur: round((iv.end - iv.start) / scale),
			Node: node, Kind: kind, Params: params,
		})
	}

	// Fleet-wide streams are shared by every node.
	var fleetOutages []interval
	if p.Link.FleetOutagesPerHour > 0 {
		for _, t := range poisson(rng.New(p.Seed, "fleet", "link"), p.Link.FleetOutagesPerHour, d) {
			fleetOutages = append(fleetOutages, interval{t, t + p.Link.FleetOutageS})
		}
	}
	basePhase := rng.New(p.Seed, "fleet", "power").Float64()

	// First pass: the link outages and power cuts of every node. The model
	// plan needs them all before any event is written, because an at-risk
	// fault may be added to one node.
	plans := make([]*nodePlan, len(nodes))
	for i, node := range nodes {
		var down []interval
		switch p.Link.Mode {
		case "windows":
			down = windowGaps(rng.New(p.Seed, node, "link"), p.Link, d)
		case "random":
			r := rng.New(p.Seed, node, "link")
			for t := r.Exp(p.Link.MeanUpS); t < d; {
				end := t + r.Exp(p.Link.MeanDownS)
				down = append(down, interval{t, end})
				t = end + r.Exp(p.Link.MeanUpS)
			}
		}
		down = append(down, fleetOutages...)
		plans[i] = &nodePlan{node: node, down: merge(down), riskDownAt: -1}
		if p.Power.CutsPerNodeHour > 0 {
			for _, t := range poisson(rng.New(p.Seed, node, "power-cut"), p.Power.CutsPerNodeHour, d) {
				plans[i].cuts = append(plans[i].cuts, powerCut{t: t, downS: p.Power.CutDownS})
			}
		}
		// Reboots come from their own stream; the model plan only needs to
		// know when the node is off.
		if c := p.Corruption; c.RebootsPerNodeHour > 0 {
			for _, t := range poisson(rng.New(p.Seed, node, "reboot"), c.RebootsPerNodeHour, d) {
				plans[i].reboots = append(plans[i].reboots, interval{t, t + c.RebootDownS})
			}
		}
	}
	if p.Model != nil {
		m := *p.Model
		tl.Model = &m
		tl.ModelDownloadS = round(p.ModelDownloadS())
		planModel(p, plans, d)
	}

	for _, np := range plans {
		node := np.node
		// Link.
		for _, iv := range np.down {
			var params map[string]float64
			if iv.start == np.riskDownAt {
				params = map[string]float64{ParamAtRisk: 1}
			}
			add(node, LinkDown, iv, params)
		}

		// Power cycle (eclipse, night).
		pw := p.Power
		if pw.CyclePeriodS > 0 && pw.CycleLowS > 0 {
			phase := math.Mod(basePhase+pw.PhaseSpread*rng.New(p.Seed, node, "power-phase").Float64(), 1) * pw.CyclePeriodS
			for start := phase - pw.CyclePeriodS; start < d; start += pw.CyclePeriodS {
				add(node, PowerLow, interval{start, start + pw.CycleLowS}, map[string]float64{"budget_pct": pw.LowBudgetPct})
			}
		}
		// Unannounced power cuts.
		for _, c := range np.cuts {
			var params map[string]float64
			if c.atRisk {
				params = map[string]float64{ParamAtRisk: 1}
			}
			add(node, PowerCut, interval{c.t, c.t + c.downS}, params)
		}
		// Corruption.
		c := p.Corruption
		for _, iv := range np.reboots {
			add(node, Reboot, iv, nil)
		}
		if c.BitFlipsPerNodeHour > 0 {
			// The arrivals come from the same stream as before the model
			// file existed. A second stream only decides where each flip
			// lands, so model_file_share_pct never moves a flip in time.
			var target *rng.Source
			if c.ModelFileSharePct > 0 {
				target = rng.New(p.Seed, node, "model-file-flip")
			}
			for _, t := range poisson(rng.New(p.Seed, node, "bit-flip"), c.BitFlipsPerNodeHour, d) {
				kind := BitFlip
				if target != nil && target.Float64()*100 < c.ModelFileSharePct {
					kind = ModelFileFlip
				}
				add(node, kind, interval{t, t}, nil)
			}
		}
		// Model updates.
		for _, dl := range np.downloads {
			add(node, ModelPublished, interval{dl.pub, dl.pub}, dl.params(scale, d))
		}
	}

	sort.SliceStable(tl.Events, func(i, j int) bool {
		a, b := tl.Events[i], tl.Events[j]
		if a.T != b.T {
			return a.T < b.T
		}
		if a.Node != b.Node {
			return a.Node < b.Node
		}
		return a.Kind < b.Kind
	})
	return tl, nil
}

// windowGaps returns the outages between periodic contact windows.
func windowGaps(r *rng.Source, l profile.Link, d float64) []interval {
	phase := r.Float64() * l.PeriodS
	var gaps []interval
	prevEnd := math.Inf(-1)
	for k := -1.0; ; k++ {
		start := phase + k*l.PeriodS + (2*r.Float64()-1)*l.JitterS
		if prevEnd < d && start > 0 {
			gaps = append(gaps, interval{math.Max(prevEnd, 0), math.Min(start, d)})
		}
		prevEnd = start + l.WindowS
		if start >= d {
			break
		}
	}
	return gaps
}

// poisson returns arrival times in [0, d) for a rate given per hour.
func poisson(r *rng.Source, perHour, d float64) []float64 {
	var ts []float64
	mean := 3600 / perHour
	for t := r.Exp(mean); t < d; t += r.Exp(mean) {
		ts = append(ts, t)
	}
	return ts
}

func merge(ivs []interval) []interval {
	sort.Slice(ivs, func(i, j int) bool { return ivs[i].start < ivs[j].start })
	var out []interval
	for _, iv := range ivs {
		if n := len(out); n > 0 && iv.start <= out[n-1].end {
			out[n-1].end = math.Max(out[n-1].end, iv.end)
			continue
		}
		out = append(out, iv)
	}
	return out
}

func round(v float64) float64 { return math.Round(v*1000) / 1000 }

// NodeNames returns node-1 .. node-n.
func NodeNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("node-%d", i+1)
	}
	return names
}
