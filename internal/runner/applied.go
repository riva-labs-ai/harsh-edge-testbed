package runner

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
)

// Kinds and params the runner adds to the applied events.
const (
	// Throttle is a heat-throttle interval, with ParamCapPct. The scorecard
	// and the simulator use the same kind string.
	Throttle = "throttle"

	ParamBudgetPct = "budget_pct"
	ParamCapPct    = "cap_pct"
	// ParamPlannedT and ParamPlannedDur are the planned start and length of
	// the event, kept next to the real ones so the drift can be read from the
	// applied log alone.
	ParamPlannedT   = "planned_t_s"
	ParamPlannedDur = "planned_duration_s"
	// ParamCmdS is how long the command that applied the fault took. The
	// event's t_s is the moment that command returned, so the fault took
	// effect between t_s - cmd_s and t_s.
	ParamCmdS = "cmd_s"
	// ParamFraction is the download fraction observed when the at-risk fault
	// was triggered.
	ParamFraction = "observed_fraction"
	// ParamCut is 1 on an event that was still active when the run ended and
	// was ended by the runner at that moment.
	ParamCut = "cut_at_run_end"
)

// Skipped is a planned event the runner did not apply, with the reason.
type Skipped struct {
	Event  compiler.Event `json:"event"`
	Reason string         `json:"reason"`
}

// Check is one verification the runner made of something it applied.
type Check struct {
	AtS    float64 `json:"at_s"`
	Object string  `json:"object"`
	What   string  `json:"what"` // "all_injected" or "rtt"
	OK     bool    `json:"ok"`
	Detail string  `json:"detail,omitempty"`
}

// Applied is the applied-faults log of one run: what the runner really did,
// with times from its own clock, in seconds from StartedAt. The scorecard
// uses Events in place of the planned timeline.
type Applied struct {
	RunID            string    `json:"run_id"`
	Profile          string    `json:"profile"`
	Seed             uint64    `json:"seed"`
	StartedAt        time.Time `json:"started_at"`
	EndedAt          time.Time `json:"ended_at"`
	PlannedDurationS float64   `json:"planned_duration_s"`
	DurationS        float64   `json:"duration_s"`
	NoFaults         bool      `json:"no_faults,omitempty"`
	Interrupted      bool      `json:"interrupted,omitempty"`
	// HeatSource says what drove the heat model: "measured" (CPU use read
	// from the pod's cgroup) or "off".
	HeatSource string `json:"heat_source"`
	// Events is never nil in a written log: an empty list means that no
	// fault was applied, which is not the same as "no log".
	Events   []compiler.Event `json:"events"`
	Skipped  []Skipped        `json:"skipped"`
	Checks   []Check          `json:"checks,omitempty"`
	Problems []string         `json:"problems,omitempty"`
}

// WriteApplied stores the log as indented JSON.
func WriteApplied(path string, a *Applied) error {
	if a.Events == nil {
		a.Events = []compiler.Event{}
	}
	if a.Skipped == nil {
		a.Skipped = []Skipped{}
	}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// ReadApplied loads an applied log. It also accepts a bare JSON array of
// events, for logs written by other tools; StartedAt is then zero.
func ReadApplied(path string) (*Applied, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	a := &Applied{}
	if strings.HasPrefix(strings.TrimSpace(string(b)), "[") {
		if err := json.Unmarshal(b, &a.Events); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	} else if err := json.Unmarshal(b, a); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if a.Events == nil {
		a.Events = []compiler.Event{}
	}
	return a, nil
}

// DriftRow compares one applied event with its plan.
type DriftRow struct {
	Kind        string  `json:"kind"`
	Node        string  `json:"node"`
	PlannedT    float64 `json:"planned_t_s"`
	AppliedT    float64 `json:"applied_t_s"`
	StartDriftS float64 `json:"start_drift_s"`
	PlannedDur  float64 `json:"planned_duration_s"`
	AppliedDur  float64 `json:"applied_duration_s"`
	DurDriftS   float64 `json:"duration_drift_s"`
	// Triggered is true for the at-risk fault, which follows the download
	// and not the planned time. Its start drift says how far the real
	// download was from the computed one, not how late the runner was.
	Triggered bool `json:"triggered,omitempty"`
	// Cut is true when the run ended while the event was active.
	Cut bool `json:"cut_at_run_end,omitempty"`
}

// Drift lists applied against planned times for every applied event that has
// a plan. Events the runner added by itself (heat throttle) are left out.
func Drift(a *Applied) []DriftRow {
	var rows []DriftRow
	for _, e := range a.Events {
		pt, ok := e.Params[ParamPlannedT]
		if !ok {
			continue
		}
		pd := e.Params[ParamPlannedDur]
		rows = append(rows, DriftRow{
			Kind: e.Kind, Node: e.Node, PlannedT: pt, AppliedT: e.T, StartDriftS: round3(e.T - pt),
			PlannedDur: pd, AppliedDur: e.Dur, DurDriftS: round3(e.Dur - pd),
			Triggered: e.Params[ParamFraction] > 0, Cut: e.Params[ParamCut] == 1,
		})
	}
	return rows
}

// DriftSummary is the spread of the start and duration drift of the events
// that were applied by time (not the triggered one, not those cut short by
// the end of the run).
type DriftSummary struct {
	Events                   int     `json:"events"`
	StartMeanS, StartMaxAbsS float64 `json:"-"`
	DurMeanS, DurMaxAbsS     float64 `json:"-"`
}

// Summarize reduces drift rows to mean and largest absolute values.
func Summarize(rows []DriftRow) DriftSummary {
	var s DriftSummary
	var durN int
	for _, r := range rows {
		if r.Triggered {
			continue
		}
		s.Events++
		s.StartMeanS += r.StartDriftS
		s.StartMaxAbsS = math.Max(s.StartMaxAbsS, math.Abs(r.StartDriftS))
		if r.Cut || compiler.IsInstant(r.Kind) {
			continue
		}
		durN++
		s.DurMeanS += r.DurDriftS
		s.DurMaxAbsS = math.Max(s.DurMaxAbsS, math.Abs(r.DurDriftS))
	}
	if s.Events > 0 {
		s.StartMeanS = round3(s.StartMeanS / float64(s.Events))
	}
	if durN > 0 {
		s.DurMeanS = round3(s.DurMeanS / float64(durN))
	}
	return s
}

// DriftText renders the drift as a table.
func DriftText(a *Applied) string {
	rows := Drift(a)
	if len(rows) == 0 {
		return "no planned events were applied\n"
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].AppliedT < rows[j].AppliedT })
	var b strings.Builder
	fmt.Fprintf(&b, "%-16s %-22s %10s %10s %8s %9s %9s %8s\n", "EVENT", "NODE", "PLANNED T", "APPLIED T", "DRIFT", "PLAN FOR", "REAL FOR", "DRIFT")
	for _, r := range rows {
		note := ""
		if r.Triggered {
			note = "  (triggered by download progress)"
		}
		if r.Cut {
			note += "  (ended by run end)"
		}
		fmt.Fprintf(&b, "%-16s %-22s %10.3f %10.3f %+8.3f %9.3f %9.3f %+8.3f%s\n",
			r.Kind, r.Node, r.PlannedT, r.AppliedT, r.StartDriftS, r.PlannedDur, r.AppliedDur, r.DurDriftS, note)
	}
	s := Summarize(rows)
	fmt.Fprintf(&b, "timed events: %d; start drift mean %+.3fs, largest %.3fs; duration drift mean %+.3fs, largest %.3fs\n",
		s.Events, s.StartMeanS, s.StartMaxAbsS, s.DurMeanS, s.DurMaxAbsS)
	return b.String()
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
