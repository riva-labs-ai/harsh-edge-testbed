package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/runner"
)

const runHelp = `Plays a compiled timeline against a real workload on a Kubernetes cluster
(kind), from this process: there is no in-cluster controller. Before it
changes anything it checks that kubectl and docker work, that both namespaces
carry the label harshedge.io/allow=true and the Chaos Mesh annotation, that
each site node has exactly one workload pod pinned to it with a CPU limit and
request, that the far-side pods and the Chaos Mesh controller are not on a
site node, and that the collector answers. Then:

  link quality     one NetworkChaos (netem: delay, loss, rate) per site node
                   on the far-side pods, held for the run and re-checked
  link_down        NetworkChaos partition for the node's pod CIDR, created and
                   deleted at the event times
  power_cut/reboot docker kill of the node container, then docker start
  power_low, heat  in-place resize of the pod's CPU limit (percent of the
                   limit in the manifest); the heat model is driven by the
                   CPU use read from the pod's cgroup
  model_published  the -publish-cmd
  at-risk fault    triggered when the download progress the workload reports
                   (pod annotation harshedge.io/progress-path) reaches the
                   planned fraction
  model_file_flip  one bit flipped in the file named by the pod annotation
                   harshedge.io/model-path, on the node

It writes applied.json (what was applied, with real times, and what was
skipped and why), fetches the records from the collector and, given a
baseline, scores the run. Ctrl-C removes every fault before it exits.

`

const baselineHelp = `Runs the workload on the cluster with no faults: only the model_published
events of the timeline are played, at their planned times. The records it
collects are the baseline that "harshedge run -baseline" and "harshedge score"
compare a faulted run with. Preflight is the same as for "harshedge run".

`

var runIDChars = regexp.MustCompile(`[^a-z0-9-]+`)

func cmdRun(args []string, baseline bool) error {
	name, help := "run", runHelp
	if baseline {
		name, help = "baseline", baselineHelp
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: harshedge %s [flags]\n\n%s", name, help)
		fs.PrintDefaults()
	}
	var tf timelineFlags
	tf.register(fs)
	var cfg runner.Config
	timeline := fs.String("timeline", "", "play this compiled timeline (JSON from \"harshedge plan -format json\") instead of compiling one from -profile and the flags next to it; its node names must be the cluster's")
	fs.StringVar(&cfg.Context, "context", "", "kubectl context (required; the current context is never used silently)")
	fs.StringVar(&cfg.SiteNamespace, "site-namespace", "harshedge-site", "namespace of the workload pods; must carry the label harshedge.io/allow=true")
	fs.StringVar(&cfg.FarNamespace, "far-namespace", "harshedge-far", "namespace of the far-side pods (collector, model server); must carry the label harshedge.io/allow=true")
	fs.StringVar(&cfg.ChaosNamespace, "chaos-namespace", "chaos-mesh", "namespace Chaos Mesh runs in")
	fs.StringVar(&cfg.Selector, "selector", "", "label selector for the workload pods in the site namespace (default: all pods)")
	fs.StringVar(&cfg.PublishCmd, "publish-cmd", runner.DefaultPublishCmd, "command that publishes a model version; placeholders {context} {far} {version} {size} {seed}")
	fs.StringVar(&cfg.CollectorService, "collector", "collector:8080", "service:port of the collector in the far namespace")
	fs.DurationVar(&cfg.Drain, "drain", runner.DefaultDrain, "wait after the run before the records are fetched, so a workload can deliver what it kept back; 0 fetches them at once")
	fs.DurationVar(&cfg.Tick, "tick", time.Second, "how often download progress is polled")
	fs.BoolVar(&cfg.DryRun, "dry-run", false, "run preflight, print what would be done and change nothing")
	runID := fs.String("run-id", "", "run id: the run field the workload puts in its records, and the label of every chaos object (default: <profile>-<workload>-<time>)")
	outDir := fs.String("out", "", "directory for the run (default: .harshedge/runs/<run-id>)")
	var workload, baseFile, refCmd *string
	if baseline {
		workload = new(string)
		*workload = "baseline"
		refCmd = fs.String("reference-cmd", "", "command that prints reference records (JSON Lines) for every item under every published model version; they are added to the baseline so an item is checked whatever version produced it")
	} else {
		workload = fs.String("workload", "workload", "name of the workload shown on the scorecard, for example naive or resilient")
		baseFile = fs.String("baseline", "", "baseline records (baseline.jsonl of \"harshedge baseline\"); without it the run is not scored")
		fs.BoolVar(&cfg.NoFaults, "no-faults", false, "play only the model_published events (what \"harshedge baseline\" does)")
		fs.BoolVar(&cfg.NoHeat, "no-heat", false, "do not run the heat model even when the profile has one")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if baseline {
		cfg.NoFaults = true
	}
	var tl *compiler.Timeline
	if *timeline != "" {
		tl = &compiler.Timeline{}
		if err := readJSONFile(*timeline, tl); err != nil {
			return fmt.Errorf("timeline: %w", err)
		}
	} else {
		var err error
		if tl, err = tf.compile(); err != nil {
			return err
		}
	}
	cfg.Timeline = tl
	cfg.RunID = *runID
	if cfg.RunID == "" {
		id := runIDChars.ReplaceAllString(strings.ToLower(tl.Profile+"-"+*workload), "-")
		if len(id) > 30 {
			id = id[:30]
		}
		cfg.RunID = strings.Trim(id, "-") + "-" + time.Now().UTC().Format("150405")
	}
	var base []collector.Record
	if baseFile != nil && *baseFile != "" {
		var err error
		if base, err = collector.ReadFile(*baseFile); err != nil {
			return fmt.Errorf("baseline: %w", err)
		}
	}
	dir := *outDir
	if dir == "" {
		dir = filepath.Join(stateDir, "runs", cfg.RunID)
	}

	// A closed terminal (SIGHUP) must clean up like Ctrl-C does.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	res, err := runner.Run(ctx, cfg, runner.OSExec{}, runner.SystemClock{}, os.Stderr)
	if cfg.DryRun {
		if err != nil {
			return err
		}
		fmt.Printf("dry run of %s: profile %s, seed %d, %gs, %d events. Nothing was changed.\n\n", cfg.RunID, tl.Profile, tl.Seed, tl.RunDurationS, len(tl.Events))
		for _, l := range res.Plan {
			fmt.Println(l)
		}
		for _, s := range res.Applied.Skipped {
			fmt.Printf("skipped: %s on %s at %gs: %s\n", s.Event.Kind, orDefault(s.Event.Node, "all nodes"), s.Event.T, s.Reason)
		}
		return nil
	}
	if res == nil || res.Applied == nil || res.Applied.StartedAt.IsZero() {
		return err // nothing was started
	}
	// Whatever happened, keep the log of what was applied.
	if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
		return errors.Join(err, mkErr)
	}
	if wErr := runner.WriteApplied(filepath.Join(dir, "applied.json"), res.Applied); wErr != nil {
		return errors.Join(err, wErr)
	}
	if wErr := writeJSONFile(filepath.Join(dir, "timeline.json"), tl); wErr != nil {
		return errors.Join(err, wErr)
	}
	if err != nil {
		return fmt.Errorf("%w (applied log kept in %s)", err, dir)
	}
	if err := collector.WriteFile(filepath.Join(dir, "records.jsonl"), res.Records); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%d records of run %s fetched", len(res.Records), cfg.RunID)
	if res.EarlyRecords > 0 {
		fmt.Fprintf(os.Stderr, "; %d were produced before the run started and are kept", res.EarlyRecords)
	}
	if res.LateRecords > 0 {
		fmt.Fprintf(os.Stderr, "; %d produced after the run ended were left out", res.LateRecords)
	}
	fmt.Fprintln(os.Stderr)

	if err := checkFetched(cfg.RunID, len(res.Records), baseline); err != nil {
		return err
	}
	if baseline {
		base = append(base, res.Records...)
		if f := strings.Fields(*refCmd); len(f) > 0 {
			out, err := runner.OSExec{Timeout: 5 * time.Minute}.Run(ctx, "", f[0], f[1:]...)
			if err != nil {
				return fmt.Errorf("reference command: %w", err)
			}
			ref, err := runner.ParseRecords(out)
			if err != nil {
				return fmt.Errorf("reference command output: %w", err)
			}
			fmt.Fprintf(os.Stderr, "%d reference records added to the baseline\n", len(ref))
			base = append(base, ref...)
		}
	}
	if len(base) == 0 {
		fmt.Printf("run %s finished; no -baseline given, so it was not scored.\n", cfg.RunID)
		fmt.Print("\nApplied against planned fault times:\n", runner.DriftText(res.Applied))
		printSkipped(res.Applied)
		fmt.Printf("\nrecords: %s\napplied: %s\n", filepath.Join(dir, "records.jsonl"), filepath.Join(dir, "applied.json"))
		return nil
	}
	rf, err := writeScored(scored{ID: cfg.RunID, Workload: *workload, Kind: "cluster", Start: res.Applied.StartedAt,
		Records: res.Records, Baseline: base, Timeline: tl, Applied: res.Applied, Dir: dir})
	if err != nil {
		return err
	}
	if *outDir == "" {
		_ = os.WriteFile(filepath.Join(stateDir, "latest"), []byte(dir+"\n"), 0o644)
	}
	printScored(tl, rf, res.Applied, dir)
	if baseline {
		fmt.Printf("baseline: %s\n", filepath.Join(dir, "baseline.jsonl"))
	}
	return nil
}

// checkFetched looks at how many records the collector held for the run. A
// baseline without records is no baseline: that is an error, so a script
// stops there and not one step later. For a faulted run it is only a warning,
// since a workload may truly have delivered nothing.
func checkFetched(runID string, records int, baseline bool) error {
	if records > 0 {
		return nil
	}
	hint := fmt.Sprintf("the collector holds no records of run %q that were produced during the run: does the run field of the workload's records match -run-id?", runID)
	if baseline {
		return errors.New("no baseline was written: " + hint)
	}
	fmt.Fprintln(os.Stderr, "warning:", hint)
	return nil
}
