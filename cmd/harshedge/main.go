// Command harshedge compiles harsh-environment profiles into fault timelines
// and scores how a workload copes with them.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/chaosmesh"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/scorecard"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/sim"
)

const usage = `harshedge: test software against harsh edge environments

Usage:
  harshedge profiles                 list built-in profiles
  harshedge plan      [flags]        compile a profile into a fault timeline
  harshedge simulate  [flags]        run a synthetic workload against a timeline, no cluster needed
  harshedge report    [latest|dir]   print the scorecard of a run
  harshedge collector [flags]        receive result records over HTTP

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
	case "collector":
		err = cmdCollector(args)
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
	format := fs.String("format", "table", "output: table, json or chaos-mesh")
	namespace := fs.String("namespace", "harshedge-demo", "target namespace for -format chaos-mesh")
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
		out, err := chaosmesh.Render(tl, *name, *namespace)
		if err != nil {
			return err
		}
		fmt.Print(out)
		return nil
	case "table":
		fmt.Printf("profile %s, seed %d, %d nodes, %gs of environment time in a %gs run (time scale %gx), %d events\n\n",
			tl.Profile, tl.Seed, len(tl.Nodes), tl.EnvDurationS, tl.RunDurationS, tl.TimeScale, len(tl.Events))
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "T (s)\tNODE\tEVENT\tFOR (s)\tDETAIL")
		for _, e := range tl.Events {
			detail := ""
			if b, ok := e.Params["budget_pct"]; ok {
				detail = fmt.Sprintf("budget %g%%", b)
			}
			fmt.Fprintf(w, "%g\t%s\t%s\t%g\t%s\n", e.T, e.Node, e.Kind, e.Dur, detail)
		}
		return w.Flush()
	}
	return fmt.Errorf("unknown -format %q", *format)
}

// runFile is what a run directory records about itself.
type runFile struct {
	ID        string                `json:"id"`
	CreatedAt time.Time             `json:"created_at"`
	Kind      string                `json:"kind"` // "simulate"
	Note      string                `json:"note"`
	Workloads []sim.Workload        `json:"workloads"`
	Cards     []scorecard.Scorecard `json:"scorecards"`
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
	baseline := map[string]string{}
	for _, r := range baseRecs {
		baseline[r.Item] = r.OutputHash
	}
	if len(baseline) != *items {
		return fmt.Errorf("baseline finished %d of %d items in %gs with no faults: lower -items or raise -duration", len(baseline), *items, tl.RunDurationS)
	}

	for _, v := range variants {
		w := sim.Workload{Variant: v, Items: *items, WorkS: *workS, FlipHitsOutputPct: *flipPct}.Defaults()
		recs, err := sim.Run(tl, w, now, rf.ID+"-"+v)
		if err != nil {
			return err
		}
		if err := collector.WriteFile(filepath.Join(dir, v+".records.jsonl"), recs); err != nil {
			return err
		}
		rf.Workloads = append(rf.Workloads, w)
		rf.Cards = append(rf.Cards, scorecard.Compute(scorecard.Input{
			RunID: rf.ID, Workload: v, Start: now, Baseline: baseline, Records: recs, Timeline: tl,
		}))
	}

	html, err := scorecard.HTML(tl, rf.Cards, simNote)
	if err != nil {
		return err
	}
	for name, v := range map[string]any{"timeline.json": tl, "baseline.json": baseline, "run.json": rf} {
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
	fmt.Printf("\nreport: %s\n", filepath.Join(dir, "report.html"))
	return nil
}

func cmdReport(args []string) error {
	dir := "latest"
	if len(args) > 0 {
		dir = args[0]
	}
	if dir == "-h" || dir == "--help" {
		fmt.Println("usage: harshedge report [latest|run-directory]")
		return nil
	}
	if dir == "latest" {
		b, err := os.ReadFile(filepath.Join(stateDir, "latest"))
		if err != nil {
			return fmt.Errorf("no runs yet in this directory: run \"harshedge simulate\" first")
		}
		dir = strings.TrimSpace(string(b))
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
	fmt.Printf("\nreport: %s\n", filepath.Join(dir, "report.html"))
	return nil
}

func printCards(tl *compiler.Timeline, rf runFile) {
	fmt.Printf("run %s: profile %s, seed %d, %d nodes, %gs of environment time in a %gs run (%gx)\n",
		rf.ID, tl.Profile, tl.Seed, len(tl.Nodes), tl.EnvDurationS, tl.RunDurationS, tl.TimeScale)
	if len(rf.Cards) == 0 {
		return
	}
	var faults []string
	for _, k := range []string{compiler.LinkDown, compiler.PowerLow, compiler.PowerCut, compiler.Reboot, compiler.BitFlip} {
		if n := rf.Cards[0].Faults[k]; n > 0 {
			faults = append(faults, fmt.Sprintf("%d %s", n, k))
		}
	}
	fmt.Printf("faults: %s\n\n", orDefault(strings.Join(faults, ", "), "none"))
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	line := func(label string, f func(scorecard.Scorecard) string) {
		fmt.Fprint(w, label)
		for _, c := range rf.Cards {
			fmt.Fprint(w, "\t", f(c))
		}
		fmt.Fprintln(w)
	}
	line("", func(c scorecard.Scorecard) string { return strings.ToUpper(c.Workload) })
	line("completed", func(c scorecard.Scorecard) string {
		return fmt.Sprintf("%g%% (%d/%d)", c.CompletedPct, c.Delivered, c.BaselineItems)
	})
	line("work redone per interruption", func(c scorecard.Scorecard) string {
		return fmt.Sprintf("%g (%d items / %d)", c.WorkRedonePerInterruption, c.WorkRedone, c.Interruptions)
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
	line("missing / duplicates", func(c scorecard.Scorecard) string { return fmt.Sprintf("%d / %d", c.Missing, c.Duplicates) })
	w.Flush()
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
	fmt.Fprintf(os.Stderr, "collector listening on %s, POST records to /v1/results, appending to %s\n", *listen, *out)
	srv := &http.Server{Addr: *listen, Handler: collector.New(f).Handler(), ReadHeaderTimeout: 10 * time.Second}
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
