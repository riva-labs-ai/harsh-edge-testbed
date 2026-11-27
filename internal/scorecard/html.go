package scorecard

import (
	"bytes"
	"fmt"
	"html/template"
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

type page struct {
	Title, Note          string
	Timeline             *compiler.Timeline
	Workloads            []string
	Rows                 []row
	Lanes                []lane
	SVGHeight, LaneWidth int
	FaultSummary         string
}

// HTML renders a self-contained report: the scorecards side by side and the
// fault timeline per node.
func HTML(tl *compiler.Timeline, cards []Scorecard, note string) (string, error) {
	p := page{Title: "Harsh edge scorecard: " + tl.Profile, Note: note, Timeline: tl, LaneWidth: 900}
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
			return fmt.Sprintf("%d missing, %s", c.Missing, plural(c.Duplicates, "duplicate"))
		})},
	}

	classes := map[string]string{compiler.LinkDown: "link", compiler.PowerLow: "low", compiler.PowerCut: "cut", compiler.Reboot: "reboot", compiler.BitFlip: "flip"}
	offsets := map[string]int{compiler.LinkDown: 0, compiler.PowerLow: 9, compiler.PowerCut: 18, compiler.Reboot: 18, compiler.BitFlip: 0}
	index := map[string]int{}
	for i, n := range tl.Nodes {
		index[n] = i
		p.Lanes = append(p.Lanes, lane{Node: n, Y: i*40 + 4})
	}
	counts := map[string]int{}
	for _, e := range tl.Events {
		counts[e.Kind]++
		i, ok := index[e.Node]
		if !ok || tl.RunDurationS <= 0 {
			continue
		}
		m := mark{
			X: e.T / tl.RunDurationS * float64(p.LaneWidth), W: e.Dur / tl.RunDurationS * float64(p.LaneWidth),
			Y: p.Lanes[i].Y + offsets[e.Kind], H: 8, Class: classes[e.Kind],
			Title: fmt.Sprintf("%s on %s at %gs for %gs", e.Kind, e.Node, e.T, e.Dur),
		}
		if e.Kind == compiler.BitFlip {
			m.W, m.H = 2, 27
		} else if m.W < 1 {
			m.W = 1
		}
		p.Lanes[i].Marks = append(p.Lanes[i].Marks, m)
	}
	p.SVGHeight = len(tl.Nodes)*40 + 4
	var parts []string
	for _, k := range []string{compiler.LinkDown, compiler.PowerLow, compiler.PowerCut, compiler.Reboot, compiler.BitFlip} {
		if counts[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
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
:root{--bg:#fff;--fg:#1a1a1a;--muted:#666;--line:#ddd;--link:#3b6fb6;--low:#d9a441;--cut:#b3402e;--reboot:#7a4fa3;--flip:#111}
@media (prefers-color-scheme:dark){:root{--bg:#161616;--fg:#eee;--muted:#aaa;--line:#3a3a3a;--link:#6fa0e0;--low:#e0b860;--cut:#e0705c;--reboot:#b08adb;--flip:#fff}}
body{background:var(--bg);color:var(--fg);font:15px/1.5 system-ui,sans-serif;max-width:980px;margin:2rem auto;padding:0 1rem}
h1{font-size:1.4rem;margin-bottom:.2rem} h2{font-size:1.1rem;margin-top:2rem}
.muted{color:var(--muted)} table{border-collapse:collapse;width:100%}
th,td{text-align:left;vertical-align:top;padding:.55rem .6rem;border-bottom:1px solid var(--line)}
td small{display:block;color:var(--muted)} .scroll{overflow-x:auto}
svg text{fill:var(--muted);font-size:11px} .lane{fill:none;stroke:var(--line)}
.link{fill:var(--link)}.low{fill:var(--low)}.cut{fill:var(--cut)}.reboot{fill:var(--reboot)}.flip{fill:var(--flip)}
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
<h2>Fault timeline</h2>
<p class="key"><span><i style="background:var(--link)"></i>link down</span><span><i style="background:var(--low)"></i>power low</span><span><i style="background:var(--cut)"></i>power cut</span><span><i style="background:var(--reboot)"></i>reboot</span><span><i style="background:var(--flip)"></i>bit flip</span></p>
<div class="scroll"><svg role="img" aria-label="Fault timeline per node" width="{{.LaneWidth}}" height="{{.SVGHeight}}" viewBox="-70 0 980 {{.SVGHeight}}">
{{range .Lanes}}<text x="-66" y="{{.Y}}" dy="18">{{.Node}}</text><rect class="lane" x="0" y="{{.Y}}" width="900" height="27"/>
{{range .Marks}}<rect class="{{.Class}}" x="{{.X}}" y="{{.Y}}" width="{{.W}}" height="{{.H}}"><title>{{.Title}}</title></rect>
{{end}}{{end}}</svg></div>
<p class="muted">Generated by harshedge. Profile values are illustrative defaults, not calibrated against flight or field data.</p>
</body></html>
`))
