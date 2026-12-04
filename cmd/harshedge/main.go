// Command harshedge compiles harsh-environment profiles into fault timelines
// and scores how a workload copes with them.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/chaosmesh"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/gaps"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/runner"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/scorecard"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/sim"
)

const usage = `harshedge: test software against harsh edge environments

Usage:
  harshedge profiles                 list built-in profiles
  harshedge plan      [flags]        compile a profile into a fault timeline
  harshedge simulate  [flags]        run a synthetic workload against a timeline, no cluster needed
  harshedge baseline  [flags]        run a real workload on a cluster with no faults and keep its records as the baseline
  harshedge run       [flags]        play a timeline against a real workload on a cluster, then score it
  harshedge score     [flags]        score records of a real run against a baseline
  harshedge report    [latest|dir]   print the scorecard and the gap report of a run
  harshedge report    A B ...        print the scorecards of several runs side by side
  harshedge report -compare A B      compare two runs gap by gap (before A, after B)
  harshedge collector [flags]        receive result records over HTTP
  harshedge riva-bridge [flags]      forward an agent's spans from Riva to the collector as records

Run "harshedge <command> -h" for the flags of a command.
`

const stateDir = ".harshedge"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "profiles":
		err = cmdProfiles()
	case "plan":
		err = cmdPlan(args)
	case "simulate":
		err = cmdSimulate(args)
	case "report":
		err = cmdReport(args)
	case "score":
		err = cmdScore(args)
	case "run":
		err = cmdRun(args, false)
	case "baseline":
		err = cmdRun(args, true)
	case "collector":
		err = cmdCollector(args)
	case "riva-bridge":
		err = cmdRivaBridge(args)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func cmdProfiles() error {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, name := range profile.Builtin() {
		p, err := profile.Load(name)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%s\t%s\n", p.Name, p.Description)
	}
	return w.Flush()
}

// timelineFlags are shared by plan and simulate.
type timelineFlags struct {
	profile, duration, scale, nodeNames string
	nodes                               int
	seed                                int64
}

func (t *timelineFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&t.profile, "profile", "orbit-leo", "built-in profile name or path to a profile YAML file")
	fs.StringVar(&t.duration, "duration", "2h", "length of the modelled period in environment time, e.g. 90m, 24h")
	fs.StringVar(&t.scale, "time-scale", "", "compress the fault schedule, e.g. 10 or 10x (default: the profile's time_scale, 1 in the built-ins)")
	fs.IntVar(&t.nodes, "nodes", 3, "number of nodes, named node-1..node-N")
	fs.StringVar(&t.nodeNames, "node-names", "", "comma-separated node names, overrides -nodes")
	fs.Int64Var(&t.seed, "seed", -1, "random seed (default: the profile's seed)")
}

func (t *timelineFlags) compile() (*compiler.Timeline, error) {
	p, err := profile.Load(t.profile)
	if err != nil {
		return nil, err
	}
	if t.scale != "" {
		v, err := strconv.ParseFloat(strings.TrimSuffix(strings.ToLower(t.scale), "x"), 64)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("bad -time-scale %q", t.scale)
		}
		p.TimeScale = v
	}
	if t.seed >= 0 {
		p.Seed = uint64(t.seed)
	}
	d, err := time.ParseDuration(t.duration)
	if err != nil {
		return nil, fmt.Errorf("bad -duration %q: use forms like 90m or 24h", t.duration)
	}
	nodes := compiler.NodeNames(t.nodes)
	if t.nodeNames != "" {
		nodes = strings.Split(t.nodeNames, ",")
	} else if t.nodes < 1 {
		return nil, fmt.Errorf("-nodes must be at least 1")
	}
	return compiler.Compile(p, nodes, d.Seconds())
}

func cmdPlan(args []string) error {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	var tf timelineFlags
	tf.register(fs)
	format := fs.String("format", "table", "output: table, json or chaos-mesh (a Chaos Mesh Workflow with the link outages and the link quality)")
	siteNS := fs.String("site-namespace", "harshedge-site", "for -format chaos-mesh: namespace of the workload pods")
	farNS := fs.String("far-namespace", "harshedge-far", "for -format chaos-mesh: namespace of the far-side pods (label harshedge.io/role=far); every chaos object is created there")
	cidrs := fs.String("node-cidrs", "", "for -format chaos-mesh: pod CIDR per node, as node=cidr,node=cidr (default: looked up with kubectl, which needs -context)")
	kctx := fs.String("context", "", "for -format chaos-mesh: kubectl context used to look up the pod CIDRs")
	name := fs.String("name", "", "Workflow name for -format chaos-mesh (default: harshedge-<profile>)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tl, err := tf.compile()
	if err != nil {
		return err
	}
	switch *format {
	case "json":
		return writeJSON(os.Stdout, tl)
	case "chaos-mesh":
		if *name == "" {
			*name = "harshedge-" + tl.Profile
		}
		o := chaosmesh.Options{Name: *name, SiteNamespace: *siteNS, FarNamespace: *farNS}
		if o.NodeCIDRs, err = nodeCIDRs(*cidrs, *kctx, tl.Nodes, runner.OSExec{}); err != nil {
			return err
		}
		out, err := chaosmesh.RenderWorkflow(tl, o)
		if err != nil {
			return err
		}
		fmt.Print(out)
		return nil
	case "table":
		fmt.Printf("profile %s, seed %d, %d nodes, %gs of environment time in a %gs run (time scale %gx), %d events\n",
			tl.Profile, tl.Seed, len(tl.Nodes), tl.EnvDurationS, tl.RunDurationS, tl.TimeScale, len(tl.Events))
		if tl.Model != nil {
			fmt.Printf("model: %g MB, one download needs %gs with the link up\n", tl.Model.SizeMB, tl.ModelDownloadS)
		}
		fmt.Println()
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "T (s)\tNODE\tEVENT\tFOR (s)\tDETAIL")
		for _, e := range tl.Events {
			fmt.Fprintf(w, "%g\t%s\t%s\t%g\t%s\n", e.T, e.Node, e.Kind, e.Dur, eventDetail(e))
		}
		return w.Flush()
	}
	return fmt.Errorf("unknown -format %q", *format)
}

// eventDetail describes the params of an event in a few words.
func eventDetail(e compiler.Event) string {
	var parts []string
	p := e.Params
	if b, ok := p["budget_pct"]; ok {
		parts = append(parts, fmt.Sprintf("budget %g%%", b))
	}
	if c, ok := p["cap_pct"]; ok {
		parts = append(parts, fmt.Sprintf("cap %g%%", c))
	}
	if e.Kind == compiler.ModelPublished {
		parts = append(parts, fmt.Sprintf("version %g", p[compiler.ParamVersion]))
		if _, ok := p[compiler.ParamDownloadEndS]; ok {
			if p[compiler.ParamDownloadCompletes] == 1 {
				parts = append(parts, fmt.Sprintf("download computed to end at %gs", p[compiler.ParamDownloadEndS]))
			} else {
				parts = append(parts, "download computed not to finish in the run")
			}
		}
		if p[compiler.ParamAtRisk] == 1 {
			kind := compiler.LinkDown
			if p[compiler.ParamAtRiskPowerCut] == 1 {
				kind = compiler.PowerCut
			}
			parts = append(parts, fmt.Sprintf("AT RISK: %s for %gs at %g%% of the download", kind, p[compiler.ParamAtRiskDownS], 100*p[compiler.ParamAtRiskFraction]))
		}
	} else if p[compiler.ParamAtRisk] == 1 {
		parts = append(parts, "at-risk fault of a model download")
	}
	return strings.Join(parts, ", ")
}

// nodeCIDRs returns the pod CIDR of each node: from the node=cidr list when
// one is given, otherwise from the cluster with kubectl.
func nodeCIDRs(list, kctx string, nodes []string, ex runner.Exec) (map[string]string, error) {
	m := map[string]string{}
	if list != "" {
		for _, pair := range strings.Split(list, ",") {
			node, cidr, ok := strings.Cut(strings.TrimSpace(pair), "=")
			if !ok || node == "" || cidr == "" {
				return nil, fmt.Errorf("bad -node-cidrs entry %q: use node=cidr", pair)
			}
			m[node] = cidr
		}
		return m, nil
	}
	if kctx == "" {
		return nil, errors.New("the Workflow needs each node's pod CIDR: pass -node-cidrs node=cidr,... or -context to look them up with kubectl")
	}
	for _, n := range nodes {
		out, err := ex.Run(context.Background(), "", "kubectl", "--context", kctx, "get", "node", n, "-o", "jsonpath={.spec.podCIDR}")
		if err != nil {
			return nil, fmt.Errorf("pod CIDR of node %s: %w (node names must be the cluster's, see -node-names)", n, err)
		}
		m[n] = strings.TrimSpace(out)
	}
	return m, nil
}

// runFile is what a run directory records about itself.
type runFile struct {
	ID        string                `json:"id"`
	CreatedAt time.Time             `json:"created_at"`
	Kind      string                `json:"kind"` // "simulate", "cluster" or "score"
	Note      string                `json:"note"`
	Workloads []sim.Workload        `json:"workloads,omitempty"`
	Cards     []scorecard.Scorecard `json:"scorecards"`
}

// reportFile is report.json: the scorecards with the gap report made from
// them, for tools that read the result of a run.
type reportFile struct {
	ID    string                `json:"id"`
	Kind  string                `json:"kind"`
	Cards []scorecard.Scorecard `json:"scorecards"`
	Gaps  []gaps.Report         `json:"gaps"`
	// Drift compares applied with planned fault times; cluster runs only.
	Drift []runner.DriftRow `json:"drift,omitempty"`
}

// reportHTML renders the report page with the gap report inside it.
func reportHTML(tl *compiler.Timeline, cards []scorecard.Scorecard, note string) (string, error) {
	frag, err := gaps.HTML(gaps.DiagnoseAll(cards))
	if err != nil {
		return "", err
	}
	return scorecard.HTMLWithExtra(tl, cards, note, template.HTML(frag))
}

const simNote = "Synthetic workload, simulated without a cluster. The naive variant keeps its position and unsent results in memory and never checks its model file. The resilient variant checkpoints after every item, keeps unsent results on disk and verifies the model checksum before each item."

func cmdSimulate(args []string) error {
	fs := flag.NewFlagSet("simulate", flag.ContinueOnError)
	var tf timelineFlags
	tf.register(fs)
	workload := fs.String("workload", "both", "synthetic workload: naive, resilient or both")
	items := fs.Int("items", 0, "items of work (default: about 60% of fault-free capacity)")
	workS := fs.Float64("work-s", 2, "CPU-seconds per item at a 100% budget")
	flipPct := fs.Float64("flip-hits-output-pct", 30, "assumed chance that a bit flip changes outputs")
	outDir := fs.String("out", "", "directory for the run (default: .harshedge/runs/<id>)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tl, err := tf.compile()
	if err != nil {
		return err
	}
	var variants []string
	switch *workload {
	case "both":
		variants = []string{sim.Naive, sim.Resilient}
	case sim.Naive, sim.Resilient:
		variants = []string{*workload}
	default:
		return fmt.Errorf("unknown -workload %q", *workload)
	}
	if *items == 0 {
		*items = sim.AutoItems(tl, *workS)
	}

	now := time.Now().UTC().Truncate(time.Second)
	rf := runFile{ID: fmt.Sprintf("%s-%s", now.Format("20060102-150405"), tl.Profile), CreatedAt: now, Kind: "simulate", Note: simNote}
	dir := *outDir
	if dir == "" {
		dir = filepath.Join(stateDir, "runs", rf.ID)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	// Baseline: the same workload on the same nodes with no faults.
	quiet := *tl
	quiet.Events = nil
	quiet.Heat.ThrottleAtC = 0
	base := sim.Workload{Variant: sim.Naive, Items: *items, WorkS: *workS}
	baseRecs, err := sim.Run(&quiet, base, now, rf.ID+"-baseline")
	if err != nil {
		return err
	}
	baseline := scorecard.ExpectedFromRecords(baseRecs)
	if len(baseline.Items) != *items {
		return fmt.Errorf("baseline finished %d of %d items in %gs with no faults: lower -items or raise -duration", len(baseline.Items), *items, tl.RunDurationS)
	}

	for _, v := range variants {
		w := sim.Workload{Variant: v, Items: *items, WorkS: *workS, FlipHitsOutputPct: *flipPct}.Defaults()
		// The applied list is the plan plus what the simulated node did by
		// itself: heat-throttle intervals and the flips that hit the model.
		recs, applied, err := sim.RunApplied(tl, w, now, rf.ID+"-"+v)
		if err != nil {
			return err
		}
		if err := collector.WriteFile(filepath.Join(dir, v+".records.jsonl"), recs); err != nil {
			return err
		}
		if err := writeJSONFile(filepath.Join(dir, v+".applied.json"), applied); err != nil {
			return err
		}
		rf.Workloads = append(rf.Workloads, w)
		in := scorecard.Input{RunID: rf.ID, Workload: v, Start: now, Records: recs, Timeline: tl, Applied: applied}
		baseline.Fill(&in)
		rf.Cards = append(rf.Cards, scorecard.Compute(in))
	}

	html, err := reportHTML(tl, rf.Cards, simNote)
	if err != nil {
		return err
	}
	report := reportFile{ID: rf.ID, Kind: rf.Kind, Cards: rf.Cards, Gaps: gaps.DiagnoseAll(rf.Cards)}
	for name, v := range map[string]any{"timeline.json": tl, "baseline.json": baseline, "run.json": rf, "report.json": report} {
		if err := writeJSONFile(filepath.Join(dir, name), v); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "report.html"), []byte(html), 0o644); err != nil {
		return err
	}
	if *outDir == "" {
		_ = os.WriteFile(filepath.Join(stateDir, "latest"), []byte(dir+"\n"), 0o644)
	}
	printCards(tl, rf)
	fmt.Print("\n", gaps.Text(report.Gaps))
	fmt.Printf("\nreport: %s\n", filepath.Join(dir, "report.html"))
	return nil
}

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `usage: harshedge report [latest|run-directory]
       harshedge report <run-a> <run-b> [...]
       harshedge report -compare [-out file.html] <run-a> <run-b>

Without flags it prints the scorecard and the gap report of a run. Given
several runs it prints their scorecards side by side, then the gap report of
each. With -compare it compares two runs gap by gap: run-a is the run before
a fix, run-b the run after it. Where several runs are named, a run directory
that holds several workloads (a simulate run) is named as directory:workload,
for example latest:naive.

`)
		fs.PrintDefaults()
	}
	compare := fs.Bool("compare", false, "compare two runs: fixed, improved, unchanged, regressed or not proven, per gap")
	out := fs.String("out", "", "with -compare: file for the HTML comparison (default: compare.html in the directory of run-b)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *compare {
		if fs.NArg() != 2 {
			return errors.New("-compare needs two runs: harshedge report -compare <run-a> <run-b>")
		}
		return compareRuns(fs.Arg(0), fs.Arg(1), *out)
	}
	if fs.NArg() > 1 {
		return reportSideBySide(fs.Args())
	}
	dir := "latest"
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	dir, err := runDir(dir)
	if err != nil {
		return err
	}
	var rf runFile
	var tl compiler.Timeline
	if err := readJSONFile(filepath.Join(dir, "run.json"), &rf); err != nil {
		return err
	}
	if err := readJSONFile(filepath.Join(dir, "timeline.json"), &tl); err != nil {
		return err
	}
	printCards(&tl, rf)
	fmt.Print("\n", gaps.Text(gaps.DiagnoseAll(rf.Cards)))
	if a, err := runner.ReadApplied(filepath.Join(dir, "applied.json")); err == nil {
		fmt.Print("\nApplied against planned fault times:\n", runner.DriftText(a))
		printSkipped(a)
	}
	fmt.Printf("\nreport: %s\n", filepath.Join(dir, "report.html"))
	return nil
}

// reportSideBySide prints the scorecards of several runs next to each other,
// then the gap report of each. A run is named as for -compare: a directory,
// or directory:workload when the directory holds several workloads. The
// header line describes the timeline of the first run; a run of another
// profile or seed is pointed out, since its numbers answer another question.
func reportSideBySide(specs []string) error {
	var all runFile
	var tl compiler.Timeline
	var ids, notes []string
	for i, spec := range specs {
		c, dir, err := loadCard(spec)
		if err != nil {
			return err
		}
		var t compiler.Timeline
		if err := readJSONFile(filepath.Join(dir, "timeline.json"), &t); err != nil {
			return err
		}
		if i == 0 {
			tl = t
		} else if t.Profile != tl.Profile || t.Seed != tl.Seed || t.RunDurationS != tl.RunDurationS {
			notes = append(notes, fmt.Sprintf("note: %s ran another timeline (profile %s, seed %d, %gs) than %s", spec, t.Profile, t.Seed, t.RunDurationS, specs[0]))
		}
		ids = append(ids, c.RunID)
		all.Cards = append(all.Cards, c)
	}
	all.ID = strings.Join(ids, ", ")
	printCards(&tl, all)
	for _, n := range notes {
		fmt.Println(n)
	}
	fmt.Print("\n", gaps.Text(gaps.DiagnoseAll(all.Cards)))
	return nil
}

// runDir resolves "latest" to the directory of the most recent run.
func runDir(dir string) (string, error) {
	if dir != "latest" {
		return dir, nil
	}
	b, err := os.ReadFile(filepath.Join(stateDir, "latest"))
	if err != nil {
		return "", fmt.Errorf("no runs yet in this directory: run \"harshedge simulate\" first")
	}
	return strings.TrimSpace(string(b)), nil
}

// loadCard returns one scorecard of a run named as "directory" or
// "directory:workload".
func loadCard(spec string) (scorecard.Scorecard, string, error) {
	dir, workload := spec, ""
	if _, err := os.Stat(spec); err != nil && spec != "latest" {
		if i := strings.LastIndex(spec, ":"); i > 0 {
			dir, workload = spec[:i], spec[i+1:]
		}
	}
	dir, err := runDir(dir)
	if err != nil {
		return scorecard.Scorecard{}, "", err
	}
	var rf runFile
	if err := readJSONFile(filepath.Join(dir, "run.json"), &rf); err != nil {
		return scorecard.Scorecard{}, "", err
	}
	var names []string
	for _, c := range rf.Cards {
		if c.Workload == workload || (workload == "" && len(rf.Cards) == 1) {
			return c, dir, nil
		}
		names = append(names, c.Workload)
	}
	if workload == "" {
		return scorecard.Scorecard{}, "", fmt.Errorf("%s holds %d workloads (%s): name one as %s:<workload>", dir, len(rf.Cards), strings.Join(names, ", "), spec)
	}
	return scorecard.Scorecard{}, "", fmt.Errorf("%s has no workload %q (it has: %s)", dir, workload, strings.Join(names, ", "))
}

func compareRuns(specA, specB, out string) error {
	a, _, err := loadCard(specA)
	if err != nil {
		return err
	}
	b, dirB, err := loadCard(specB)
	if err != nil {
		return err
	}
	c := gaps.Compare(a, b)
	fmt.Print(gaps.CompareText(c))
	frag, err := gaps.CompareHTML(c)
	if err != nil {
		return err
	}
	if out == "" {
		out = filepath.Join(dirB, "compare.html")
	}
	page := comparePage(fmt.Sprintf("Harsh edge gap comparison: %s (%s) against %s (%s)", a.RunID, a.Workload, b.RunID, b.Workload), frag)
	if err := os.WriteFile(out, []byte(page), 0o644); err != nil {
		return err
	}
	if err := writeJSONFile(strings.TrimSuffix(out, filepath.Ext(out))+".json", c); err != nil {
		return err
	}
	fmt.Printf("\ncomparison: %s\n", out)
	return nil
}

// comparePage wraps the comparison fragment in a page with the same plain
// style as the report.
func comparePage(title, fragment string) string {
	return `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>` + template.HTMLEscapeString(title) + `</title>
<style>
:root{--bg:#fff;--fg:#1a1a1a;--muted:#666;--line:#ddd}
@media (prefers-color-scheme:dark){:root{--bg:#161616;--fg:#eee;--muted:#aaa;--line:#3a3a3a}}
body{background:var(--bg);color:var(--fg);font:15px/1.5 system-ui,sans-serif;max-width:980px;margin:2rem auto;padding:0 1rem}
h1{font-size:1.4rem;margin-bottom:.2rem} h2{font-size:1.1rem;margin-top:2rem}
.muted{color:var(--muted)} table{border-collapse:collapse;width:100%}
th,td{text-align:left;vertical-align:top;padding:.55rem .6rem;border-bottom:1px solid var(--line)}
td small{display:block;color:var(--muted)} .scroll{overflow-x:auto}
</style></head><body>
<h1>` + template.HTMLEscapeString(title) + `</h1>
` + fragment + `
<p class="muted">Generated by harshedge.</p>
</body></html>
`
}

func printSkipped(a *runner.Applied) {
	if len(a.Skipped) > 0 {
		fmt.Printf("\nPlanned events that were not applied (%d):\n", len(a.Skipped))
		for _, s := range a.Skipped {
			fmt.Printf("  %s on %s at %gs: %s\n", s.Event.Kind, orDefault(s.Event.Node, "all nodes"), s.Event.T, s.Reason)
		}
	}
	if len(a.Problems) > 0 {
		fmt.Printf("\nProblems the runner noted (%d):\n", len(a.Problems))
		for _, p := range a.Problems {
			fmt.Printf("  %s\n", p)
		}
	}
}

func printCards(tl *compiler.Timeline, rf runFile) {
	fmt.Printf("run %s: profile %s, seed %d, %d nodes, %gs of environment time in a %gs run (%gx)\n",
		rf.ID, tl.Profile, tl.Seed, len(tl.Nodes), tl.EnvDurationS, tl.RunDurationS, tl.TimeScale)
	if len(rf.Cards) == 0 {
		return
	}
	// The cards of one run may count different faults: each has its own
	// applied list (heat throttling depends on what the workload did).
	known := []string{compiler.LinkDown, compiler.PowerLow, compiler.PowerCut, compiler.Reboot, compiler.BitFlip, compiler.ModelFileFlip, compiler.ModelPublished, runner.Throttle}
	for _, c := range rf.Cards {
		var faults []string
		seen := map[string]bool{}
		for _, k := range known {
			seen[k] = true
			if n := c.Faults[k]; n > 0 {
				faults = append(faults, fmt.Sprintf("%d %s", n, k))
			}
		}
		var other []string
		for k := range c.Faults {
			if !seen[k] {
				other = append(other, k)
			}
		}
		sort.Strings(other)
		for _, k := range other {
			faults = append(faults, fmt.Sprintf("%d %s", c.Faults[k], k))
		}
		fmt.Printf("events (%s, %s): %s\n", c.Workload, orDefault(c.FaultSource, "planned"), orDefault(strings.Join(faults, ", "), "none"))
	}
	fmt.Println()
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	line := func(label string, f func(scorecard.Scorecard) string) {
		fmt.Fprint(w, label)
		for _, c := range rf.Cards {
			fmt.Fprint(w, "\t", f(c))
		}
		fmt.Fprintln(w)
	}
	// has reports whether any card carries the number; lines without one are left out.
	has := func(f func(scorecard.Scorecard) bool) bool {
		for _, c := range rf.Cards {
			if f(c) {
				return true
			}
		}
		return false
	}
	const none = "not reported"
	line("", func(c scorecard.Scorecard) string { return strings.ToUpper(c.Workload) })
	line("completed", func(c scorecard.Scorecard) string {
		return fmt.Sprintf("%g%% (%d/%d)", c.CompletedPct, c.Delivered, c.BaselineItems)
	})
	line("work redone", func(c scorecard.Scorecard) string {
		if c.Interruptions == 0 {
			return fmt.Sprintf("%d items, no interruptions", c.WorkRedone)
		}
		return fmt.Sprintf("%d items, %g per interruption (%d)", c.WorkRedone, c.WorkRedonePerInterruption, c.Interruptions)
	})
	line("recovery time", func(c scorecard.Scorecard) string {
		if c.Recoveries == 0 {
			return "not measured"
		}
		return fmt.Sprintf("median %gs, max %gs", c.RecoveryMedianS, c.RecoveryMaxS)
	})
	line("silent errors", func(c scorecard.Scorecard) string {
		return fmt.Sprintf("%d (%g%% of delivered)", c.SilentErrors, c.SilentErrorPct)
	})
	line("caught errors", func(c scorecard.Scorecard) string {
		return fmt.Sprintf("%d (%d never completed)", c.CaughtErrors, c.Failed)
	})
	line("missing items", func(c scorecard.Scorecard) string {
		if c.MissingNotReached > 0 {
			return fmt.Sprintf("%d (%d lost, %d not reached)", c.Missing, c.MissingLost, c.MissingNotReached)
		}
		return strconv.Itoa(c.Missing)
	})
	line("duplicate deliveries", func(c scorecard.Scorecard) string { return strconv.Itoa(c.Duplicates) })
	if has(func(c scorecard.Scorecard) bool { return c.Degraded+c.Unverified > 0 }) {
		line("degraded / unverified", func(c scorecard.Scorecard) string { return fmt.Sprintf("%d / %d", c.Degraded, c.Unverified) })
	}
	if has(func(c scorecard.Scorecard) bool { return len(c.WrongByCause) > 0 }) {
		line("wrong answers by cause", func(c scorecard.Scorecard) string { return orDefault(countText(c.WrongByCause), "none") })
	}
	if has(func(c scorecard.Scorecard) bool { return c.Deadlines != nil }) {
		line("deadline misses", func(c scorecard.Scorecard) string {
			d := c.Deadlines
			if d == nil {
				return none
			}
			if d.Items == 0 {
				return "no deadlines set"
			}
			return fmt.Sprintf("%g%% (%d/%d)", d.MissedPct, d.Missed, d.Items)
		})
		line("p95 latency", func(c scorecard.Scorecard) string {
			d := c.Deadlines
			if d == nil {
				return none
			}
			return fmt.Sprintf("%gms normal (%d), %gms throttled (%d)", d.P95NormalMs, d.NormalSamples, d.P95ThrottledMs, d.ThrottledSamples)
		})
	}
	if has(func(c scorecard.Scorecard) bool { return c.Updates != nil }) {
		line("update outcome", func(c scorecard.Scorecard) string {
			u := c.Updates
			if u == nil {
				return none
			}
			return fmt.Sprintf("%d applied, %d rolled back, %d left on old, %d broken", u.Applied, u.RolledBack, u.LeftOnOld, u.Broken)
		})
	}
	if has(func(c scorecard.Scorecard) bool { return c.FleetSpread != nil }) {
		line("fleet version spread", func(c scorecard.Scorecard) string {
			f := c.FleetSpread
			if f == nil {
				return none
			}
			return fmt.Sprintf("longest split %gs, %g%% non-latest (%d/%d)", f.LongestSplitS, f.NonLatestPct, f.NonLatestOutputs, f.Outputs)
		})
	}
	if has(func(c scorecard.Scorecard) bool { return c.Coverage != nil }) {
		line("coverage", func(c scorecard.Scorecard) string {
			v := c.Coverage
			if v == nil {
				return none
			}
			return fmt.Sprintf("%g%% (%d/%d steps)", v.CoveredPct, v.Covered, len(v.Phases))
		})
	}
	w.Flush()
}

// countText renders a count map as "3 a, 1 b" in key order.
func countText(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%d %s", m[k], k)
	}
	return strings.Join(parts, ", ")
}

func cmdCollector(args []string) error {
	fs := flag.NewFlagSet("collector", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:8080", "address to listen on")
	out := fs.String("out", "records.jsonl", "file to append records to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	f, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	fmt.Fprintf(os.Stderr, "collector listening on %s, POST records to /v1/results, GET them from /v1/records[?run=<id>], appending to %s\n", *listen, *out)
	srv := &http.Server{Addr: *listen, Handler: collector.New(f).HandlerWithRecords(*out), ReadHeaderTimeout: 10 * time.Second}
	return srv.ListenAndServe()
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func writeJSON(f *os.File, v any) error {
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeJSONFile(path string, v any) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return writeJSON(f, v)
}

func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
