// Package profile defines an environment profile and loads it from YAML.
package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/miniyaml"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/profiles"
)

// Profile describes one harsh environment.
type Profile struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	TimeScale   float64    `json:"time_scale"`
	Seed        uint64     `json:"seed"`
	Link        Link       `json:"link"`
	Power       Power      `json:"power"`
	Heat        Heat       `json:"heat"`
	Corruption  Corruption `json:"corruption"`
}

// Link describes connectivity. Mode "windows" gives one contact window per
// period (a ground pass). Mode "random" alternates up and down periods of
// random length. Mode "none" or empty leaves the link up.
type Link struct {
	Mode    string  `json:"mode"`
	PeriodS float64 `json:"period_s,omitempty"`
	WindowS float64 `json:"window_s,omitempty"`
	JitterS float64 `json:"jitter_s,omitempty"`

	MeanUpS   float64 `json:"mean_up_s,omitempty"`
	MeanDownS float64 `json:"mean_down_s,omitempty"`

	// Outages that hit every node at the same moment.
	FleetOutagesPerHour float64 `json:"fleet_outages_per_hour,omitempty"`
	FleetOutageS        float64 `json:"fleet_outage_s,omitempty"`

	Up LinkQuality `json:"up"`
}

// LinkQuality is the link's behaviour while it is up.
type LinkQuality struct {
	DelayMs       float64 `json:"delay_ms"`
	JitterMs      float64 `json:"jitter_ms"`
	LossPct       float64 `json:"loss_pct"`
	BandwidthKbps float64 `json:"bandwidth_kbps"`
}

// Power describes the compute budget. A cycle lowers the budget for part of
// each period (eclipse, night). Cuts remove power without warning.
type Power struct {
	NormalBudgetPct float64 `json:"normal_budget_pct"`
	CyclePeriodS    float64 `json:"cycle_period_s,omitempty"`
	CycleLowS       float64 `json:"cycle_low_s,omitempty"`
	LowBudgetPct    float64 `json:"low_budget_pct,omitempty"`
	// 0 puts every node at the same point in the cycle, 1 spreads them evenly at random.
	PhaseSpread     float64 `json:"phase_spread,omitempty"`
	CutsPerNodeHour float64 `json:"cuts_per_node_hour,omitempty"`
	CutDownS        float64 `json:"cut_down_s,omitempty"`
}

// Heat is a two-parameter thermal model. Temperature rises with CPU use and
// falls toward ambient. A zero ThrottleAtC turns the model off.
type Heat struct {
	AmbientC       float64 `json:"ambient_c"`
	RiseCPerS      float64 `json:"rise_c_per_s"`
	CoolPerS       float64 `json:"cool_per_s"`
	ThrottleAtC    float64 `json:"throttle_at_c"`
	ResumeAtC      float64 `json:"resume_at_c"`
	ThrottleCapPct float64 `json:"throttle_cap_pct"`
}

// Corruption describes data faults and sudden restarts.
type Corruption struct {
	BitFlipsPerNodeHour float64 `json:"bit_flips_per_node_hour,omitempty"`
	RebootsPerNodeHour  float64 `json:"reboots_per_node_hour,omitempty"`
	RebootDownS         float64 `json:"reboot_down_s,omitempty"`
}

// Parse reads a profile from YAML, applies defaults and validates it.
// Unknown fields are rejected so a typo cannot silently disable a fault.
func Parse(data []byte) (*Profile, error) {
	doc, err := miniyaml.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("parse profile: %w", err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("parse profile: %w", err)
	}
	var p Profile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("parse profile: %w", err)
	}
	if p.TimeScale == 0 {
		p.TimeScale = 1
	}
	if p.Power.NormalBudgetPct == 0 {
		p.Power.NormalBudgetPct = 100
	}
	if p.Link.Mode == "" {
		p.Link.Mode = "none"
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// Validate checks the profile for values the compiler cannot use.
func (p *Profile) Validate() error {
	var errs []string
	bad := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	if p.Name == "" {
		bad("name is required")
	}
	if p.TimeScale <= 0 {
		bad("time_scale must be above 0")
	}
	switch p.Link.Mode {
	case "none":
	case "windows":
		if p.Link.PeriodS <= 0 || p.Link.WindowS <= 0 {
			bad("link: windows mode needs period_s and window_s above 0")
		}
		if p.Link.WindowS >= p.Link.PeriodS {
			bad("link: window_s must be shorter than period_s")
		}
		if p.Link.JitterS < 0 || 2*p.Link.JitterS >= p.Link.PeriodS-p.Link.WindowS {
			bad("link: jitter_s must be at least 0 and under half the gap between windows")
		}
	case "random":
		if p.Link.MeanUpS <= 0 || p.Link.MeanDownS <= 0 {
			bad("link: random mode needs mean_up_s and mean_down_s above 0")
		}
	default:
		bad("link: unknown mode %q (use windows, random or none)", p.Link.Mode)
	}
	if p.Link.FleetOutagesPerHour < 0 || (p.Link.FleetOutagesPerHour > 0 && p.Link.FleetOutageS <= 0) {
		bad("link: fleet outages need fleet_outage_s above 0")
	}
	pw := p.Power
	if pw.NormalBudgetPct <= 0 || pw.NormalBudgetPct > 100 {
		bad("power: normal_budget_pct must be in (0, 100]")
	}
	if pw.CyclePeriodS < 0 || pw.CycleLowS < 0 || pw.CycleLowS > pw.CyclePeriodS {
		bad("power: cycle_low_s must be between 0 and cycle_period_s")
	}
	if pw.CyclePeriodS > 0 && pw.CycleLowS > 0 && (pw.LowBudgetPct <= 0 || pw.LowBudgetPct > 100) {
		bad("power: low_budget_pct must be in (0, 100] when a cycle is set")
	}
	if pw.PhaseSpread < 0 || pw.PhaseSpread > 1 {
		bad("power: phase_spread must be between 0 and 1")
	}
	if pw.CutsPerNodeHour < 0 || (pw.CutsPerNodeHour > 0 && pw.CutDownS <= 0) {
		bad("power: cuts need cut_down_s above 0")
	}
	h := p.Heat
	if h.ThrottleAtC != 0 {
		if h.RiseCPerS <= 0 || h.CoolPerS <= 0 {
			bad("heat: rise_c_per_s and cool_per_s must be above 0")
		}
		if h.ResumeAtC >= h.ThrottleAtC || h.ResumeAtC <= h.AmbientC {
			bad("heat: need ambient_c < resume_at_c < throttle_at_c")
		}
		if h.ThrottleCapPct <= 0 || h.ThrottleCapPct > 100 {
			bad("heat: throttle_cap_pct must be in (0, 100]")
		}
	}
	c := p.Corruption
	if c.BitFlipsPerNodeHour < 0 || c.RebootsPerNodeHour < 0 || (c.RebootsPerNodeHour > 0 && c.RebootDownS <= 0) {
		bad("corruption: rates must be at least 0 and reboots need reboot_down_s above 0")
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid profile %q: %s", p.Name, strings.Join(errs, "; "))
	}
	return nil
}

// Builtin lists the names of the built-in profiles.
func Builtin() []string {
	entries, _ := fs.ReadDir(profiles.FS, ".")
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".yaml") {
			names = append(names, strings.TrimSuffix(e.Name(), ".yaml"))
		}
	}
	sort.Strings(names)
	return names
}

// Load returns a built-in profile by name, or reads a YAML file when the
// argument is a path.
func Load(nameOrPath string) (*Profile, error) {
	if data, err := profiles.FS.ReadFile(nameOrPath + ".yaml"); err == nil {
		return Parse(data)
	}
	data, err := os.ReadFile(nameOrPath)
	if err != nil {
		return nil, fmt.Errorf("no built-in profile or file named %q (built-in: %s)", nameOrPath, strings.Join(Builtin(), ", "))
	}
	return Parse(data)
}
