package gaps

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/scorecard"
)

// numbers renders "a = 1; b = 2".
func numbers(ns []Number) string {
	parts := make([]string, len(ns))
	for i, n := range ns {
		parts[i] = fmt.Sprintf("%s = %g", n.Name, n.Value)
	}
	return strings.Join(parts, "; ")
}

// counts renders "3 power_cut, 1 none".
func counts(ns []Number) string {
	parts := make([]string, len(ns))
	for i, n := range ns {
		parts[i] = fmt.Sprintf("%g %s", n.Value, n.Name)
	}
	return strings.Join(parts, ", ")
}

// linkText describes one cause link in a sentence.
func linkText(l scorecard.CauseLink) string {
	s := fmt.Sprintf("%s %s", l.Item, l.Problem)
	if l.Node != "" {
		s += " on " + l.Node
	}
	s += fmt.Sprintf(" at %gs", l.AtS)
	if l.Cause != "" {
		s += ", cause " + l.Cause
	}
	if l.Fault == "" {
		return s + "; no fault on that node before it"
	}
	if l.GapS == 0 {
		return s + fmt.Sprintf("; most recent fault %s at %gs, still active", l.Fault, l.FaultAtS)
	}
	return s + fmt.Sprintf("; most recent fault %s at %gs, ended %gs earlier", l.Fault, l.FaultAtS, l.GapS)
}

// updateText describes one update outcome in a sentence.
func updateText(o scorecard.UpdateOutcome) string {
	s := fmt.Sprintf("%s%s on %s: %s, published at %gs", scorecard.UpdatePrefix, o.Version, o.Node, o.Outcome, o.PublishedAtS)
	if o.Attempted {
		return s + fmt.Sprintf(", attempted at %gs", o.AttemptAtS)
	}
	return s + ", no attempt reported"
}

func affectedText(f Finding) string {
	return fmt.Sprintf("%d %s (%g%% of %d)", f.Affected, f.AffectedUnit, f.AffectedPct, f.AffectedOf)
}

func proofText(f Finding) string {
	if f.ProofTarget == TargetZero {
		return fmt.Sprintf("%s = %g now; a re-run must show 0", f.Proof.Name, f.Proof.Value)
	}
	return fmt.Sprintf("%s = %g now; a re-run must show a lower figure", f.Proof.Name, f.Proof.Value)
}

func lastFaultsText(e Evidence) string {
	if e.LinksListed == 0 {
		return ""
	}
	return fmt.Sprintf("most recent fault before, over %s: %s", plural(e.LinksListed, "listed cause link"), counts(e.LastFaults))
}

func uncoveredText(p scorecard.PhaseCoverage) string {
	return fmt.Sprintf("%s: %d link outages, %d power cuts or reboots over %s", p.Phase, p.LinkDownHits, p.PowerHits, plural(p.Records, "record"))
}

func heading(r Report) string {
	s := "Gap report: " + r.Workload
	var parts []string
	if r.RunID != "" {
		parts = append(parts, "run "+r.RunID)
	}
	if r.Profile != "" {
		parts = append(parts, "profile "+r.Profile)
	}
	if r.FaultSource != "" {
		parts = append(parts, r.FaultSource+" faults")
	}
	if len(parts) > 0 {
		s += " (" + strings.Join(parts, ", ") + ")"
	}
	return s
}

func foundText(r Report) string {
	if len(r.Findings) == 0 {
		return "No gaps found by the rule table."
	}
	return fmt.Sprintf("%s found, ranked by items affected.", plural(len(r.Findings), "gap"))
}

// Text renders gap reports for a terminal.
func Text(reports []Report) string {
	var b strings.Builder
	for i, r := range reports {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%s\n%s\n", strings.ToUpper(heading(r)), r.Coverage.Message)
		for _, p := range r.Coverage.Uncovered {
			fmt.Fprintf(&b, "  not covered - %s\n", uncoveredText(p))
		}
		fmt.Fprintf(&b, "%s\n", foundText(r))
		for _, f := range r.Findings {
			fmt.Fprintf(&b, "\n%d. %s [%s] - %s\n", f.Rank, f.Gap, f.Severity, affectedText(f))
			fmt.Fprintf(&b, "   signature: %s\n", f.Signature)
			fmt.Fprintf(&b, "   evidence:  %s\n", numbers(f.Evidence.Numbers))
			if s := lastFaultsText(f.Evidence); s != "" {
				fmt.Fprintf(&b, "              %s\n", s)
			}
			for _, l := range f.Evidence.Examples {
				fmt.Fprintf(&b, "              %s\n", linkText(l))
			}
			for _, o := range f.Evidence.Updates {
				fmt.Fprintf(&b, "              %s\n", updateText(o))
			}
			for _, n := range f.Evidence.Notes {
				fmt.Fprintf(&b, "   note:      %s\n", n)
			}
			fmt.Fprintf(&b, "   fix:       %s\n", f.Fix)
			fmt.Fprintf(&b, "   proof:     %s\n", proofText(f))
		}
		if len(r.Untested) > 0 {
			b.WriteString("\nNot tested by this run (absence proves nothing):\n")
			for _, u := range r.Untested {
				fmt.Fprintf(&b, "  %s: %s\n", u.Gap, u.Reason)
			}
		}
	}
	return b.String()
}

func runText(r Report) string {
	s := fmt.Sprintf("%s, %s", r.Workload, plural(len(r.Findings), "gap"))
	if r.RunID != "" {
		s = "run " + r.RunID + ", " + s
	}
	return s
}

func summaryText(c Comparison) string {
	if len(c.Gaps) == 0 {
		return "No gaps found in either run."
	}
	var parts []string
	for _, v := range []string{Fixed, Improved, Unchanged, Regressed, NotProven} {
		if n := c.Counts[v]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, strings.ReplaceAll(v, "_", " ")))
		}
	}
	return strings.Join(parts, ", ") + "."
}

func proofChange(g GapChange) string {
	target := "target 0"
	if g.ProofTarget == TargetLower {
		target = "target lower"
	}
	return fmt.Sprintf("%s: %g -> %g (%s)", g.ProofMetric, g.Before, g.After, target)
}

func affectedChange(g GapChange) string {
	return fmt.Sprintf("%d -> %d %s", g.AffectedBefore, g.AffectedAfter, g.AffectedUnit)
}

// CompareText renders a comparison for a terminal.
func CompareText(c Comparison) string {
	var b strings.Builder
	fmt.Fprintf(&b, "GAP COMPARISON\nbefore: %s\nafter:  %s\n%s\n", runText(c.Before), runText(c.After), summaryText(c))
	for _, g := range c.Gaps {
		fmt.Fprintf(&b, "\n%-10s %s\n", strings.ToUpper(strings.ReplaceAll(g.Verdict, "_", " ")), g.Gap)
		fmt.Fprintf(&b, "           %s\n", proofChange(g))
		fmt.Fprintf(&b, "           affected: %s\n", affectedChange(g))
		if g.Note != "" {
			fmt.Fprintf(&b, "           %s\n", g.Note)
		}
	}
	if len(c.Notes) > 0 {
		b.WriteString("\nNotes:\n")
		for _, n := range c.Notes {
			fmt.Fprintf(&b, "  %s\n", n)
		}
	}
	return b.String()
}

var funcs = template.FuncMap{
	"heading": heading, "found": foundText, "affected": affectedText, "proof": proofText,
	"numbers": numbers, "lastFaults": lastFaultsText, "link": linkText, "update": updateText,
	"uncovered": uncoveredText, "run": runText, "summary": summaryText,
	"proofChange": proofChange, "affectedChange": affectedChange,
	"label": func(s string) string { return strings.ReplaceAll(s, "_", " ") },
}

// The fragments use only elements and classes the report page already
// styles (h2, p.muted, table, td small, div.scroll), plus class names that
// start with "gap" for a page that wants to style them.
var reportTmpl = template.Must(template.New("gaps").Funcs(funcs).Parse(`{{range .}}<section class="gaps">
<h2>{{heading .}}</h2>
<p class="gap-coverage gap-coverage-{{.Coverage.Verdict}}">{{.Coverage.Message}}</p>
{{if .Coverage.Uncovered}}<ul class="muted">{{range .Coverage.Uncovered}}<li>Not covered: {{uncovered .}}</li>{{end}}</ul>
{{end}}<p>{{found .}}</p>
{{if .Findings}}<div class="scroll"><table>
<tr><th>#</th><th>Gap</th><th>Evidence</th><th>Fix</th><th>Proof on re-run</th></tr>
{{range .Findings}}<tr class="gap gap-{{.Severity}}" id="gap-{{.ID}}"><td>{{.Rank}}</td><td><strong>{{.Gap}}</strong><small>{{.Severity}}: {{affected .}}</small><small>{{.Signature}}</small></td><td>{{numbers .Evidence.Numbers}}{{with lastFaults .Evidence}}<small>{{.}}</small>{{end}}{{range .Evidence.Examples}}<small>{{link .}}</small>{{end}}{{range .Evidence.Updates}}<small>{{update .}}</small>{{end}}{{range .Evidence.Notes}}<small>{{.}}</small>{{end}}</td><td>{{.Fix}}</td><td>{{proof .}}</td></tr>
{{end}}</table></div>
{{end}}{{if .Untested}}<p class="muted">Not tested by this run (absence proves nothing): {{range $i, $u := .Untested}}{{if $i}}; {{end}}{{$u.Gap}} ({{$u.Reason}}){{end}}.</p>
{{end}}</section>
{{end}}`))

var compareTmpl = template.Must(template.New("compare").Funcs(funcs).Parse(`<section class="gaps gaps-compare">
<h2>Gap comparison</h2>
<p class="muted">Before: {{run .Before}}. After: {{run .After}}.</p>
<p>{{summary .}}</p>
{{if .Gaps}}<div class="scroll"><table>
<tr><th>Verdict</th><th>Gap</th><th>Proof number</th><th>Affected</th></tr>
{{range .Gaps}}<tr class="gap gap-{{.Verdict}}"><td><strong>{{label .Verdict}}</strong></td><td>{{.Gap}}{{if .Note}}<small>{{.Note}}</small>{{end}}</td><td>{{proofChange .}}</td><td>{{affectedChange .}}</td></tr>
{{end}}</table></div>
{{end}}{{if .Notes}}<ul class="muted">{{range .Notes}}<li>{{.}}</li>{{end}}</ul>
{{end}}</section>
`))

// HTML renders gap reports as an HTML fragment (one <section> per report,
// no <html> or <style>) for the report page to embed.
func HTML(reports []Report) (string, error) {
	var buf bytes.Buffer
	if err := reportTmpl.Execute(&buf, reports); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// CompareHTML renders a comparison as an HTML fragment.
func CompareHTML(c Comparison) (string, error) {
	var buf bytes.Buffer
	if err := compareTmpl.Execute(&buf, c); err != nil {
		return "", err
	}
	return buf.String(), nil
}
