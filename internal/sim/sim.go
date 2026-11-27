// Package sim runs a synthetic batch workload against a timeline without a
// cluster. It exists so the profile, timeline and scorecard pipeline can be
// tried on a laptop. It is a model of a workload, not a real one: real
// containers on Kubernetes are the job of the controller and node agent.
package sim

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/model"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/rng"
)

// Variants of the synthetic workload.
const (
	// Naive keeps its position and its unsent results in memory and never
	// checks its model file.
	Naive = "naive"
	// Resilient checkpoints after every item, keeps unsent results on disk
	// and verifies the model file checksum before each item.
	Resilient = "resilient"
)

// Workload describes the synthetic job.
type Workload struct {
	Variant string  `json:"variant"`
	Items   int     `json:"items"`
	WorkS   float64 `json:"work_s"` // CPU-seconds per item at a 100% budget
	// Extra CPU-seconds per item that the resilient variant pays to checkpoint.
	CheckpointCostS float64 `json:"checkpoint_cost_s"`
	// CPU-seconds the resilient variant needs to reload a corrupted model.
	ReloadS float64 `json:"reload_s"`
	// Chance that a bit flip lands where it changes outputs. An assumption
	// about the workload, not a measured value.
	FlipHitsOutputPct float64 `json:"flip_hits_output_pct"`
}

// Defaults fills unset fields.
func (w Workload) Defaults() Workload {
	if w.Variant == "" {
		w.Variant = Naive
	}
	if w.WorkS == 0 {
		w.WorkS = 2
	}
	if w.CheckpointCostS == 0 {
		w.CheckpointCostS = 0.1
	}
	if w.ReloadS == 0 {
		w.ReloadS = 20
	}
	if w.FlipHitsOutputPct == 0 {
		w.FlipHitsOutputPct = 30
	}
	return w
}

// AutoItems sizes the job to about 60% of what the nodes could do in a
// fault-free run, so a healthy workload has room to finish.
func AutoItems(tl *compiler.Timeline, workS float64) int {
	n := int(0.6 * tl.RunDurationS * tl.NormalBudgetPct / 100 * float64(len(tl.Nodes)) / workS)
	if n < len(tl.Nodes) {
		n = len(tl.Nodes)
	}
	return n
}

// ItemID names item i.
func ItemID(i int) string { return fmt.Sprintf("item-%05d", i) }

func hash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Baseline returns the expected output hash per item.
func Baseline(items int) map[string]string {
	out := make(map[string]string, items)
	for i := 0; i < items; i++ {
		out[ItemID(i)] = hash("ok", ItemID(i))
	}
	return out
}

type nodeState struct {
	name    string
	shard   []int
	pos     int // next item in the shard
	durable int // last checkpointed position (resilient)
	prog    float64
	reload  float64
	buffer  []collector.Record
	corrupt bool
	flips   int
	down    bool
	thermal *model.Node
	flipRng *rng.Source
	events  []compiler.Event
}

// Run plays the workload against the timeline and returns the records the
// collector would have received, in order of arrival.
func Run(tl *compiler.Timeline, w Workload, start time.Time, runID string) ([]collector.Record, error) {
	w = w.Defaults()
	if w.Variant != Naive && w.Variant != Resilient {
		return nil, fmt.Errorf("unknown workload %q (use %s or %s)", w.Variant, Naive, Resilient)
	}
	if w.Items <= 0 {
		return nil, fmt.Errorf("items must be above 0")
	}
	const dt = 1.0
	nodes := make([]*nodeState, len(tl.Nodes))
	index := map[string]*nodeState{}
	for i, name := range tl.Nodes {
		nodes[i] = &nodeState{name: name, thermal: model.NewNode(tl.Heat), flipRng: rng.New(tl.Seed, name, "flip-effect")}
		index[name] = nodes[i]
	}
	for i := 0; i < w.Items; i++ {
		n := nodes[i%len(nodes)]
		n.shard = append(n.shard, i)
	}
	for _, e := range tl.Events {
		if n := index[e.Node]; n != nil {
			n.events = append(n.events, e)
		}
	}
	cost := w.WorkS
	if w.Variant == Resilient {
		cost += w.CheckpointCostS
	}
	at := func(s float64) time.Time { return start.Add(time.Duration(math.Round(s*1000)) * time.Millisecond) }

	var out []collector.Record
	for t := 0.0; t < tl.RunDurationS; t += dt {
		end := math.Min(t+dt, tl.RunDurationS)
		for _, n := range nodes {
			down, linkDown := false, false
			budget := tl.NormalBudgetPct
			for _, e := range n.events {
				switch {
				case e.Kind == compiler.BitFlip:
					if e.T >= t && e.T < end {
						n.flips++
						if n.flipRng.Float64()*100 < w.FlipHitsOutputPct {
							n.corrupt = true
						}
					}
				case e.T < end && e.End() > t:
					switch e.Kind {
					case compiler.PowerCut, compiler.Reboot:
						down = true
					case compiler.LinkDown:
						linkDown = true
					case compiler.PowerLow:
						budget = math.Min(budget, e.Params["budget_pct"])
					}
				}
			}
			if down {
				if !n.down {
					// Unclean stop: the item in flight is lost either way.
					n.prog, n.reload = 0, 0
					if w.Variant == Naive {
						n.pos, n.buffer = 0, nil // position and unsent results were in memory
					} else {
						n.pos = n.durable
					}
				}
				n.down = true
				n.thermal.Step(tl.Heat, 0, end-t)
				continue
			}
			n.down = false

			capFrac := n.thermal.CapPct(tl.Heat, budget) / 100
			util := 0.0
			if n.pos < len(n.shard) {
				util = capFrac
				cpu := (end - t) * capFrac
				for cpu > 0 && n.pos < len(n.shard) {
					if w.Variant == Resilient && n.prog == 0 && n.reload == 0 && n.corrupt {
						n.corrupt, n.reload = false, w.ReloadS // checksum mismatch: reload a clean copy
					}
					if n.reload > 0 {
						used := math.Min(cpu, n.reload)
						n.reload -= used
						cpu -= used
						continue
					}
					used := math.Min(cpu, cost-n.prog)
					n.prog += used
					cpu -= used
					if n.prog < cost-1e-9 {
						break
					}
					id := ItemID(n.shard[n.pos])
					h := hash("ok", id)
					if n.corrupt {
						h = hash("corrupt", id, n.name, fmt.Sprint(n.flips))
					}
					n.buffer = append(n.buffer, collector.Record{Run: runID, Item: id, OutputHash: h, Node: n.name, TS: at(end)})
					n.pos++
					n.durable = n.pos
					n.prog = 0
				}
			}
			n.thermal.Step(tl.Heat, util, end-t)

			if !linkDown && len(n.buffer) > 0 {
				for _, r := range n.buffer {
					r.ReceivedAt = at(end)
					out = append(out, r)
				}
				n.buffer = nil
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ReceivedAt.Before(out[j].ReceivedAt) })
	return out, nil
}
