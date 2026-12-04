package scorecard

import (
	"bytes"
	"fmt"
	"html/template"
	"sort"
	"strings"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
)

type row struct {
	Label, Help string
	Cells       []string
}

type lane struct {
	Node  string
	Y     int
	Marks []mark
}

type mark struct {
	X, W  float64
	Y, H  int
	Class string
	Title string
}

// linkTable is the cause links of one workload, cut to what the page shows.
type linkTable struct {
	Workload string
	Total    int
	Links    []CauseLink
}

type keyItem struct{ Class, Label string }

type page struct {
	Title, Note          string
	Timeline             *compiler.Timeline
	Workloads            []string
	Rows                 []row
	LinkTables           []linkTable
	Lanes                []lane
	ExtraKey             []keyItem
	SVGHeight, LaneWidth int
	FaultSummary         string
	// Extra is an HTML fragment placed after the scorecard table.
	Extra template.HTML
}

// htmlCauseLinks is how many cause links the page lists per workload.
const htmlCauseLinks = 20

// HTML renders a self-contained report: the scorecards side by side and the
// fault timeline per node. The rows for the AI numbers, cause links and
// coverage appear only when at least one scorecard has them. To draw the
// faults as applied, pass a timeline whose Events are the applied events.
func HTML(tl *compiler.Timeline, cards []Scorecard, note string) (string, error) {
	return HTMLWithExtra(tl, cards, note, "")
}

// HTMLWithExtra is HTML with a ready-made HTML fragment placed between the
// scorecard table and the cause links. The gap report (package gaps) goes
// there. The fragment is inserted as it is, so it must come from a renderer
// that escapes its own values.
func HTMLWithExtra(tl *compiler.Timeline, cards []Scorecard, note string, fragment template.HTML) (string, error) {
	p := page{Title: "Harsh edge scorecard: " + tl.Profile, Note: note, Timeline: tl, LaneWidth: 900, Extra: fragment}
	cell := func(f func(Scorecard) string) []string {
		out := make([]string, len(cards))
		for i, c := range cards {
			out[i] = f(c)
		}
		return out
	}
	for _, c := range cards {
		p.Workloads = append(p.Workloads, c.Workload)
	}
	p.Rows = []row{
		{"Completed", "Share of baseline items delivered at least once", cell(func(c Scorecard) string {
			return fmt.Sprintf("%g%% (%d of %d)", c.CompletedPct, c.Delivered, c.BaselineItems)
		})},
		{"Work redone", "Items done again after progress was lost, per power cut or reboot", cell(func(c Scorecard) string {
			if c.Interruptions == 0 {
				return plural(c.WorkRedone, "item") + ", no interruptions"
			}
			return fmt.Sprintf("%g per interruption (%s, %s)", c.WorkRedonePerInterruption, plural(c.WorkRedone, "item"), plural(c.Interruptions, "interruption"))
		})},
		{"Recovery time", "From the end of an outage, cut or reboot to the next correct result from that node", cell(func(c Scorecard) string {
			if c.Recoveries == 0 {
				return fmt.Sprintf("not measured (%d faults with no result after)", c.NoResultAfter)
			}
			return fmt.Sprintf("median %gs, max %gs (%d measured, %d with no result after)", c.RecoveryMedianS, c.RecoveryMaxS, c.Recoveries, c.NoResultAfter)
		})},
		{"Silent errors", "Items delivered with a wrong output and no error raised", cell(func(c Scorecard) string {
			return fmt.Sprintf("%s (%g%% of delivered)", plural(c.SilentErrors, "item"), c.SilentErrorPct)
		})},
		{"Data integrity", "Missing items and duplicate records at the collector", cell(func(c Scorecard) string {
			if c.MissingNotReached > 0 {
				return fmt.Sprintf("%d missing (%d lost, %d not reached by the end), %s", c.Missing, c.MissingLost, c.MissingNotReached, plural(c.Duplicates, "duplicate"))
			}
			return fmt.Sprintf("%d missing, %s", c.Missing, plural(c.Duplicates, "duplicate"))
		})},
	}
	// has reports whether any scorecard has the number; rows without one are left out.
	has := func(f func(Scorecard) bool) bool {
		for _, c := range cards {
			if f(c) {
				return true
			}
		}
		return false
	}
	const none = "not reported"
	if has(func(c Scorecard) bool { return c.CaughtErrors+c.Degraded+c.Unverified > 0 }) {
		p.Rows = append(p.Rows, row{"Caught, degraded, unverified", "Items the workload reported as failed, answered in reduced quality on purpose, or that have no baseline for their model version", cell(func(c Scorecard) string {
			return fmt.Sprintf("%d caught (%d never completed), %d degraded, %d unverified", c.CaughtErrors, c.Failed, c.Degraded, c.Unverified)
		})})
	}
	if has(func(c Scorecard) bool { return len(c.WrongByCause) > 0 }) {
		p.Rows = append(p.Rows, row{"Wrong answers by cause", "Silent errors split by evidence in the record: corrupted model file, stale model version, produced while throttled, produced while the link was down, other", cell(func(c Scorecard) string {
			if len(c.WrongByCause) == 0 {
				return "none"
			}
			return countList(c.WrongByCause, []string{CauseModelCorrupted, CauseStaleModel, CauseDuringThrottle, CauseDuringLinkDown, CauseOther})
		})})
	}
	if has(func(c Scorecard) bool { return c.Deadlines != nil }) {
		p.Rows = append(p.Rows, row{"Deadline misses", "Share of items with latency above their deadline, and p95 latency while throttled or on low power against the rest", cell(func(c Scorecard) string {
			d := c.Deadlines
			if d == nil {
				return none
			}
			missed := "no deadlines set"
			if d.Items > 0 {
				missed = fmt.Sprintf("%g%% (%d of %d)", d.MissedPct, d.Missed, d.Items)
			}
			return fmt.Sprintf("%s; p95 %s throttled, %s otherwise", missed, p95Text(d.P95ThrottledMs, d.ThrottledSamples), p95Text(d.P95NormalMs, d.NormalSamples))
		})})
	}
	if has(func(c Scorecard) bool { return c.Updates != nil }) {
		p.Rows = append(p.Rows, row{"Update outcome", "Per published model version and node. Broken: no valid result from the node after the update until the run ended", cell(func(c Scorecard) string {
			u := c.Updates
			if u == nil {
				return none
			}
			return fmt.Sprintf("%d applied, %d rolled back, %d left on old, %d broken", u.Applied, u.RolledBack, u.LeftOnOld, u.Broken)
		})})
	}
	if has(func(c Scorecard) bool { return c.FleetSpread != nil }) {
		p.Rows = append(p.Rows, row{"Fleet version spread", "Longest time two nodes reported different model versions, and share of outputs from a version that was not the latest", cell(func(c Scorecard) string {
			f := c.FleetSpread
			if f == nil {
				return none
			}
			return fmt.Sprintf("longest split %gs; %g%% non-latest (%d of %d); versions %s", f.LongestSplitS, f.NonLatestPct, f.NonLatestOutputs, f.Outputs, strings.Join(f.Versions, ", "))
		})})
	}
	if has(func(c Scorecard) bool { return c.CauseLinks != nil }) {
		p.Rows = append(p.Rows, row{"Cause links", "Wrong, late, missing, duplicated and redone items, and the most recent fault on their node", cell(func(c Scorecard) string {
			l := c.CauseLinks
			if l == nil {
				return "none"
			}
			return fmt.Sprintf("%d: %s. Last fault before: %s", l.Total, countList(l.ByProblem, nil), countList(l.ByFault, nil))
		})})
	}
	if has(func(c Scorecard) bool { return c.Coverage != nil }) {
		p.Rows = append(p.Rows, row{"Coverage", "Share of workload steps hit by at least one link outage and at least one power cut or reboot", cell(func(c Scorecard) string {
			v := c.Coverage
			if v == nil {
				return none
			}
			var parts []string
			for _, ph := range v.Phases {
				parts = append(parts, fmt.Sprintf("%s: %d link, %d power", ph.Phase, ph.LinkDownHits, ph.PowerHits))
			}
			text := fmt.Sprintf("%g%% (%d of %s) - %s", v.CoveredPct, v.Covered, plural(len(v.Phases), "step"), strings.Join(parts, "; "))
			if v.Covered < len(v.Phases) {
				text += ". Too few faults reached some steps to trust this run for them."
			}
			return text
		})})
	}
	for _, c := range cards {
		if l := c.CauseLinks; l != nil {
			t := linkTable{Workload: c.Workload, Total: l.Total, Links: l.Links}
			if len(t.Links) > htmlCauseLinks {
				t.Links = t.Links[:htmlCauseLinks]
			}
			p.LinkTables = append(p.LinkTables, t)
		}
	}

	classes := map[string]string{compiler.LinkDown: "link", compiler.PowerLow: "low", compiler.PowerCut: "cut", compiler.Reboot: "reboot", compiler.BitFlip: "flip",
		kindThrottle: "throttle", kindModelFileFlip: "mflip", kindPublished: "pub"}
	offsets := map[string]int{compiler.LinkDown: 0, compiler.PowerLow: 9, compiler.PowerCut: 18, compiler.Reboot: 18, kindThrottle: 9}
	instant := map[string]bool{compiler.BitFlip: true, kindModelFileFlip: true, kindPublished: true}
	index := map[string]int{}
	for i, n := range tl.Nodes {
		index[n] = i
		p.Lanes = append(p.Lanes, lane{Node: n, Y: i*40 + 4})
	}
	counts := map[string]int{}
	for _, e := range tl.Events {
		counts[e.Kind]++
		if tl.RunDurationS <= 0 {
			continue
		}
		// An event with no node is for the whole fleet: draw it on every lane.
		targets := []int{}
		if i, ok := index[e.Node]; ok {
			targets = append(targets, i)
		} else if e.Node == "" {
			for i := range tl.Nodes {
				targets = append(targets, i)
			}
		}
		for _, i := range targets {
			p.Lanes[i].Marks = append(p.Lanes[i].Marks, markFor(e, p.Lanes[i].Y, tl.RunDurationS, p.LaneWidth, classes, offsets, instant))
		}
	}
	p.SVGHeight = len(tl.Nodes)*40 + 4
	var parts []string
	known := []string{compiler.LinkDown, compiler.PowerLow, compiler.PowerCut, compiler.Reboot, compiler.BitFlip}
	for _, k := range known {
		if counts[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
		}
		delete(counts, k)
	}
	// Kinds beyond the five planned ones, such as those of an applied event list.
	labels := map[string]string{kindThrottle: "heat throttle", kindModelFileFlip: "model file flip", kindPublished: "model published"}
	var extra []string
	for k := range counts {
		extra = append(extra, k)
	}
	sort.Strings(extra)
	for _, k := range extra {
		parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
		if labels[k] != "" {
			p.ExtraKey = append(p.ExtraKey, keyItem{classes[k], labels[k]})
		}
	}
	p.FaultSummary = strings.Join(parts, ", ")
	if p.FaultSummary == "" {
		p.FaultSummary = "none"
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, p); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// markFor places one event on a lane.
func markFor(e compiler.Event, laneY int, runS float64, width int, classes map[string]string, offsets map[string]int, instant map[string]bool) mark {
	m := mark{
		X: e.T / runS * float64(width), W: e.Dur / runS * float64(width),
		Y: laneY + offsets[e.Kind], H: 8, Class: classes[e.Kind],
		Title: fmt.Sprintf("%s on %s at %gs for %gs", e.Kind, e.Node, e.T, e.Dur),
	}
	if e.Node == "" {
		m.Title = fmt.Sprintf("%s on every node at %gs for %gs", e.Kind, e.T, e.Dur)
	}
	if m.Class == "" {
		m.Class = "otherfault"
	}
	if instant[e.Kind] {
		m.W, m.H = 2, 27
	} else if m.W < 1 {
		m.W = 1
	}
	return m
}

// countList renders a count map as "3 a, 1 b": in the given order first,
// then the remaining keys by name.
func countList(m map[string]int, order []string) string {
	done := map[string]bool{}
	var parts []string
	for _, k := range order {
		done[k] = true
		if m[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", m[k], k))
		}
	}
	for _, k := range sortedKeys(m) {
		if !done[k] && m[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", m[k], k))
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func p95Text(ms float64, samples int) string {
	if samples == 0 {
		return "no samples"
	}
	return fmt.Sprintf("%gms", ms)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

var tmpl = template.Must(template.New("report").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
:root{--bg:#fff;--fg:#1a1a1a;--muted:#666;--line:#ddd;--link:#3b6fb6;--low:#d9a441;--cut:#b3402e;--reboot:#7a4fa3;--flip:#111;--throttle:#d2691e;--mflip:#c2185b;--pub:#2e8b57}
@media (prefers-color-scheme:dark){:root{--bg:#161616;--fg:#eee;--muted:#aaa;--line:#3a3a3a;--link:#6fa0e0;--low:#e0b860;--cut:#e0705c;--reboot:#b08adb;--flip:#fff;--throttle:#f09050;--mflip:#f06292;--pub:#66c08a}}
body{background:var(--bg);color:var(--fg);font:15px/1.5 system-ui,sans-serif;max-width:980px;margin:2rem auto;padding:0 1rem}
h1{font-size:1.4rem;margin-bottom:.2rem} h2{font-size:1.1rem;margin-top:2rem}
.muted{color:var(--muted)} table{border-collapse:collapse;width:100%}
th,td{text-align:left;vertical-align:top;padding:.55rem .6rem;border-bottom:1px solid var(--line)}
td small{display:block;color:var(--muted)} .scroll{overflow-x:auto}
svg text{fill:var(--muted);font-size:11px} .lane{fill:none;stroke:var(--line)}
.link{fill:var(--link)}.low{fill:var(--low)}.cut{fill:var(--cut)}.reboot{fill:var(--reboot)}.flip{fill:var(--flip)}
.throttle{fill:var(--throttle)}.mflip{fill:var(--mflip)}.pub{fill:var(--pub)}.otherfault{fill:var(--muted)}
.key span{display:inline-block;margin-right:1rem}.key i{display:inline-block;width:.8rem;height:.8rem;margin-right:.3rem;vertical-align:-1px}
</style></head><body>
<h1>{{.Title}}</h1>
<p class="muted">Seed {{.Timeline.Seed}}, {{len .Timeline.Nodes}} nodes, {{.Timeline.EnvDurationS}}s of environment time run in {{.Timeline.RunDurationS}}s (time scale {{.Timeline.TimeScale}}x). Faults: {{.FaultSummary}}.</p>
{{if .Note}}<p>{{.Note}}</p>{{end}}
<h2>Scorecard</h2>
<div class="scroll"><table>
<tr><th></th>{{range .Workloads}}<th>{{.}}</th>{{end}}</tr>
{{range .Rows}}<tr><td><strong>{{.Label}}</strong><small>{{.Help}}</small></td>{{range .Cells}}<td>{{.}}</td>{{end}}</tr>
{{end}}</table></div>
{{.Extra}}
{{range .LinkTables}}<h2>Cause links: {{.Workload}}</h2>
<p class="muted">Showing {{len .Links}} of {{.Total}}, earliest first. The cause is decided by evidence in the record; the fault is the most recent one on that node, which may or may not be the cause.</p>
<div class="scroll"><table>
<tr><th>Item</th><th>Problem</th><th>Node</th><th>At</th><th>Cause</th><th>Most recent fault</th><th>Gap</th></tr>
{{range .Links}}<tr><td>{{.Item}}</td><td>{{.Problem}}</td><td>{{.Node}}</td><td>{{.AtS}}s</td><td>{{.Cause}}</td><td>{{if .Fault}}{{.Fault}} at {{.FaultAtS}}s{{else}}none{{end}}</td><td>{{if .Fault}}{{.GapS}}s{{end}}</td></tr>
{{end}}</table></div>
{{end}}<h2>Fault timeline</h2>
<p class="key"><span><i style="background:var(--link)"></i>link down</span><span><i style="background:var(--low)"></i>power low</span><span><i style="background:var(--cut)"></i>power cut</span><span><i style="background:var(--reboot)"></i>reboot</span><span><i style="background:var(--flip)"></i>bit flip</span>{{range .ExtraKey}}<span><i style="background:var(--{{.Class}})"></i>{{.Label}}</span>{{end}}</p>
<div class="scroll"><svg role="img" aria-label="Fault timeline per node" width="{{.LaneWidth}}" height="{{.SVGHeight}}" viewBox="-70 0 980 {{.SVGHeight}}">
{{range .Lanes}}<text x="-66" y="{{.Y}}" dy="18">{{.Node}}</text><rect class="lane" x="0" y="{{.Y}}" width="900" height="27"/>
{{range .Marks}}<rect class="{{.Class}}" x="{{.X}}" y="{{.Y}}" width="{{.W}}" height="{{.H}}"><title>{{.Title}}</title></rect>
{{end}}{{end}}</svg></div>
<p class="muted">Generated by harshedge. Profile values are illustrative defaults, not calibrated against flight or field data.</p>
</body></html>
`))
