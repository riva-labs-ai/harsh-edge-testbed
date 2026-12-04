package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/gaps"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/runner"
)

// quiet sends the command's standard output to a file for the test's length
// and returns what was written.
func quiet(t *testing.T, f func() error) (string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdout")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = out
	runErr := f()
	os.Stdout = old
	out.Close()
	b, _ := os.ReadFile(path)
	return string(b), runErr
}

// scoreFixture writes a baseline of four items on two nodes under two model
// versions, a run with one wrong answer, one missing item and one item done
// twice, a timeline and an applied log.
func scoreFixture(t *testing.T) (dir string, start time.Time) {
	t.Helper()
	dir = t.TempDir()
	start = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	at := func(s float64) time.Time { return start.Add(time.Duration(s * float64(time.Second))) }
	rec := func(run, item, hash, node, version, sha string, s float64) collector.Record {
		return collector.Record{Run: run, Item: item, OutputHash: hash, Node: node, TS: at(s), ReceivedAt: at(s + 0.1),
			ModelVersion: version, ModelSHA256: sha, Phase: "infer"}
	}
	var base []collector.Record
	for i, item := range []string{"i0", "i1", "i2", "i3"} {
		node := []string{"n1", "n2"}[i%2]
		base = append(base, rec("base", item, item+"-v0", node, "v0", "sha0", float64(i)))
		base = append(base, rec("reference", item, item+"-v1", node, "v1", "sha1", 0))
	}
	recs := []collector.Record{
		rec("r1", "i0", "i0-v0", "n1", "v0", "sha0", 2),
		rec("r1", "i1", "i1-v0", "n2", "v0", "sha0", 3),
		rec("r1", "i0", "i0-v0", "n1", "v0", "sha0", 40), // done again after the power cut
		rec("r1", "i2", "garbage", "n1", "v1", "torn", 50),
		rec("other", "i3", "i3-v0", "n2", "v0", "sha0", 5), // another run's record
	}
	tl := compiler.Timeline{Profile: "fixture", Seed: 3, TimeScale: 1, EnvDurationS: 60, RunDurationS: 60, Nodes: []string{"n1", "n2"},
		Events: []compiler.Event{{T: 10, Dur: 10, Node: "n1", Kind: compiler.PowerCut}, {T: 30, Dur: 5, Node: "n2", Kind: compiler.LinkDown}}}
	applied := runner.Applied{RunID: "r1", Profile: "fixture", StartedAt: start, EndedAt: at(60), PlannedDurationS: 60, DurationS: 60,
		Events: []compiler.Event{
			{T: 10.3, Dur: 10.1, Node: "n1", Kind: compiler.PowerCut, Params: map[string]float64{runner.ParamPlannedT: 10, runner.ParamPlannedDur: 10}},
			{T: 31, Dur: 5, Node: "n2", Kind: compiler.LinkDown, Params: map[string]float64{runner.ParamPlannedT: 30, runner.ParamPlannedDur: 5}},
			{T: 20, Node: "n1", Kind: compiler.ModelPublished, Params: map[string]float64{"version": 1}},
			{T: 20, Node: "n2", Kind: compiler.ModelPublished, Params: map[string]float64{"version": 1}},
		}}
	if err := collector.WriteFile(filepath.Join(dir, "base.jsonl"), base); err != nil {
		t.Fatal(err)
	}
	if err := collector.WriteFile(filepath.Join(dir, "recs.jsonl"), recs); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONFile(filepath.Join(dir, "tl.json"), tl); err != nil {
		t.Fatal(err)
	}
	if err := runner.WriteApplied(filepath.Join(dir, "applied.json"), &applied); err != nil {
		t.Fatal(err)
	}
	return dir, start
}

func TestScoreCommand(t *testing.T) {
	dir, _ := scoreFixture(t)
	out := filepath.Join(dir, "out")
	text, err := quiet(t, func() error {
		return cmdScore([]string{"-records", filepath.Join(dir, "recs.jsonl"), "-baseline", filepath.Join(dir, "base.jsonl"),
			"-timeline", filepath.Join(dir, "tl.json"), "-applied", filepath.Join(dir, "applied.json"), "-run", "r1", "-workload", "naive", "-out", out})
	})
	if err != nil {
		t.Fatal(err)
	}
	var rf runFile
	if err := readJSONFile(filepath.Join(out, "run.json"), &rf); err != nil {
		t.Fatal(err)
	}
	if len(rf.Cards) != 1 || rf.ID != "r1" || rf.Kind != "score" {
		t.Fatalf("run file: %+v", rf)
	}
	c := rf.Cards[0]
	if c.Workload != "naive" || c.BaselineItems != 4 || c.RecordsSeen != 4 || c.Delivered != 3 || c.Missing != 1 ||
		c.SilentErrors != 1 || c.WorkRedone != 1 || c.Interruptions != 1 || c.FaultSource != "applied" {
		t.Errorf("scorecard: %+v", c)
	}
	// The torn model is told apart by its checksum, from the reference records.
	if c.WrongByCause["model_corrupted"] != 1 {
		t.Errorf("wrong by cause: %v", c.WrongByCause)
	}
	// Faults are the applied ones, not the plan's.
	if c.Faults[compiler.ModelPublished] != 2 || c.Faults[compiler.PowerCut] != 1 {
		t.Errorf("faults: %v", c.Faults)
	}
	var rep reportFile
	if err := readJSONFile(filepath.Join(out, "report.json"), &rep); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, f := range rep.Gaps[0].Findings {
		found[f.ID] = true
	}
	// The missing item is the last one of its node: n2 never got to it, so
	// it is not a lost result and the in-memory queue rule stays quiet.
	if c.MissingNotReached != 1 || c.MissingLost != 0 {
		t.Errorf("missing: %d lost, %d not reached", c.MissingLost, c.MissingNotReached)
	}
	if !found[gaps.NoCheckpoint] || !found[gaps.ModelNotVerified] || found[gaps.InMemoryQueue] {
		t.Errorf("gap findings: %v", found)
	}
	if len(rep.Drift) != 2 || rep.Drift[0].StartDriftS != 0.3 {
		t.Errorf("drift: %+v", rep.Drift)
	}
	html, err := os.ReadFile(filepath.Join(out, "report.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`class="gaps"`, "No checkpoint", "applied.json", "<h2>Scorecard</h2>"} {
		if !strings.Contains(string(html), want) {
			t.Errorf("report.html lacks %q", want)
		}
	}
	for _, name := range []string{"records.jsonl", "baseline.jsonl", "timeline.json", "applied.json"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Errorf("%s not written: %v", name, err)
		}
	}
	for _, want := range []string{"work redone", "duplicate deliveries", "caught errors", "wrong answers by cause", "GAP REPORT: NAIVE", "start drift mean"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
}

func TestScoreWithoutAppliedUsesThePlan(t *testing.T) {
	dir, start := scoreFixture(t)
	out := filepath.Join(dir, "out")
	_, err := quiet(t, func() error {
		return cmdScore([]string{"-records", filepath.Join(dir, "recs.jsonl"), "-baseline", filepath.Join(dir, "base.jsonl"),
			"-timeline", filepath.Join(dir, "tl.json"), "-run", "r1", "-start", start.Format(time.RFC3339), "-out", out})
	})
	if err != nil {
		t.Fatal(err)
	}
	var rf runFile
	if err := readJSONFile(filepath.Join(out, "run.json"), &rf); err != nil {
		t.Fatal(err)
	}
	if c := rf.Cards[0]; c.FaultSource != "planned" || c.Faults[compiler.ModelPublished] != 0 || rf.Note != plannedNote {
		t.Errorf("scorecard: %+v note %q", c, rf.Note)
	}
	if _, err := os.Stat(filepath.Join(out, "applied.json")); err == nil {
		t.Error("applied.json written although none was given")
	}
}

func TestScoreNeedsItsInputs(t *testing.T) {
	dir, _ := scoreFixture(t)
	if err := cmdScore([]string{"-records", filepath.Join(dir, "recs.jsonl")}); err == nil {
		t.Error("score ran without a baseline and a timeline")
	}
	empty := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := cmdScore([]string{"-records", filepath.Join(dir, "recs.jsonl"), "-baseline", empty, "-timeline", filepath.Join(dir, "tl.json"), "-out", filepath.Join(dir, "o")})
	if err == nil || !strings.Contains(err.Error(), "baseline has no records") {
		t.Errorf("empty baseline: %v", err)
	}
}

func TestSimulateReportAndCompare(t *testing.T) {
	dir := t.TempDir()
	text, err := quiet(t, func() error {
		return cmdSimulate([]string{"-profile", "drone-fleet", "-duration", "6h", "-time-scale", "10", "-out", dir})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "GAP REPORT: NAIVE") || !strings.Contains(text, "(naive, applied)") {
		t.Errorf("simulate output:\n%s", text)
	}
	html, _ := os.ReadFile(filepath.Join(dir, "report.html"))
	if !strings.Contains(string(html), `class="gaps"`) {
		t.Error("the simulate report has no gap report")
	}
	var rep reportFile
	if err := readJSONFile(filepath.Join(dir, "report.json"), &rep); err != nil || len(rep.Gaps) != 2 {
		t.Fatalf("report.json: %v %+v", err, rep)
	}
	// The scorecards use the applied list: the simulator's throttle
	// intervals are in it, and they are not in the plan.
	var rf runFile
	if err := readJSONFile(filepath.Join(dir, "run.json"), &rf); err != nil {
		t.Fatal(err)
	}
	for _, c := range rf.Cards {
		if c.FaultSource != "applied" {
			t.Errorf("%s scored from %q", c.Workload, c.FaultSource)
		}
	}

	out := filepath.Join(dir, "cmp.html")
	text, err = quiet(t, func() error { return cmdReport([]string{"-compare", "-out", out, dir + ":naive", dir + ":resilient"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "fixed") {
		t.Errorf("comparison output:\n%s", text)
	}
	page, _ := os.ReadFile(out)
	if !strings.Contains(string(page), "gaps-compare") || !strings.Contains(string(page), "<!DOCTYPE html>") {
		t.Error("comparison page not written")
	}
	var cmp gaps.Comparison
	if err := readJSONFile(filepath.Join(dir, "cmp.json"), &cmp); err != nil || len(cmp.Gaps) == 0 {
		t.Errorf("comparison JSON: %v", err)
	}
	// A directory with two workloads must be named with one.
	if _, err := quiet(t, func() error { return cmdReport([]string{"-compare", dir, dir}) }); err == nil || !strings.Contains(err.Error(), "holds 2 workloads") {
		t.Errorf("ambiguous run accepted: %v", err)
	}
	if _, err := quiet(t, func() error { return cmdReport([]string{"-compare", dir + ":naive"}) }); err == nil {
		t.Error("-compare with one run accepted")
	}
	if text, err = quiet(t, func() error { return cmdReport([]string{dir}) }); err != nil || !strings.Contains(text, "GAP REPORT: RESILIENT") {
		t.Errorf("report: %v\n%s", err, text)
	}
}

// Several runs given to "report" are printed side by side, each with its gap
// report; a run of another timeline is pointed out.
func TestReportSeveralRuns(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for dir, seed := range map[string]string{a: "42", b: "7"} {
		if _, err := quiet(t, func() error {
			return cmdSimulate([]string{"-profile", "drone-fleet", "-duration", "1h", "-seed", seed, "-out", dir})
		}); err != nil {
			t.Fatal(err)
		}
	}
	text, err := quiet(t, func() error { return cmdReport([]string{a + ":naive", a + ":resilient"}) })
	if err != nil {
		t.Fatal(err)
	}
	var header string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "NAIVE") && strings.Contains(line, "RESILIENT") {
			header = line
		}
	}
	if header == "" || !strings.Contains(text, "GAP REPORT: NAIVE") || !strings.Contains(text, "GAP REPORT: RESILIENT") {
		t.Errorf("no side-by-side scorecard with both gap reports:\n%s", text)
	}
	if strings.Contains(text, "ran another timeline") {
		t.Errorf("two workloads of one run were called different timelines:\n%s", text)
	}
	if text, err = quiet(t, func() error { return cmdReport([]string{a + ":naive", b + ":naive"}) }); err != nil || !strings.Contains(text, "ran another timeline (profile drone-fleet, seed 7") {
		t.Errorf("runs of different seeds: %v\n%s", err, text)
	}
	// A directory with two workloads must be named with one, as for -compare.
	if _, err := quiet(t, func() error { return cmdReport([]string{a, b}) }); err == nil || !strings.Contains(err.Error(), "holds 2 workloads") {
		t.Errorf("ambiguous run accepted: %v", err)
	}
}

type fakeExec struct{ calls []string }

func (f *fakeExec) Run(_ context.Context, _ string, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if strings.Contains(args[len(args)-3], "missing") {
		return "", errors.New("not found")
	}
	return "10.244.7.0/24\n", nil
}

func TestNodeCIDRs(t *testing.T) {
	m, err := nodeCIDRs("a=10.0.1.0/24, b=10.0.2.0/24", "", nil, nil)
	if err != nil || m["a"] != "10.0.1.0/24" || m["b"] != "10.0.2.0/24" {
		t.Errorf("list: %v %v", m, err)
	}
	if _, err := nodeCIDRs("a", "", nil, nil); err == nil {
		t.Error("bad list accepted")
	}
	if _, err := nodeCIDRs("", "", []string{"a"}, nil); err == nil || !strings.Contains(err.Error(), "-node-cidrs") {
		t.Errorf("no list and no context: %v", err)
	}
	f := &fakeExec{}
	m, err = nodeCIDRs("", "kind-x", []string{"w1"}, f)
	if err != nil || m["w1"] != "10.244.7.0/24" || len(f.calls) != 1 || !strings.HasPrefix(f.calls[0], "kubectl --context kind-x get node w1") {
		t.Errorf("lookup: %v %v %v", m, err, f.calls)
	}
	if _, err := nodeCIDRs("", "kind-x", []string{"missing"}, f); err == nil {
		t.Error("lookup of an unknown node did not fail")
	}
}

func TestPlanChaosMeshAndTable(t *testing.T) {
	args := []string{"-profile", "remote-site", "-duration", "24h", "-seed", "4", "-node-names", "w1,w2"}
	text, err := quiet(t, func() error {
		return cmdPlan(append(args, "-format", "chaos-mesh", "-far-namespace", "far", "-site-namespace", "site", "-node-cidrs", "w1=10.244.1.0/24,w2=10.244.2.0/24"))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kind: Workflow", "namespace: 'far'", "10.244.2.0/24", "action: netem", "harshedge.io/role: far"} {
		if !strings.Contains(text, want) {
			t.Errorf("Workflow lacks %q", want)
		}
	}
	if _, err := quiet(t, func() error { return cmdPlan(append(args, "-format", "chaos-mesh")) }); err == nil {
		t.Error("a Workflow was rendered without pod CIDRs")
	}
	text, err = quiet(t, func() error { return cmdPlan(args) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"model_published", "version 1", "AT RISK", "model: 400 MB"} {
		if !strings.Contains(text, want) {
			t.Errorf("plan table lacks %q:\n%s", want, text)
		}
	}
	var tl compiler.Timeline
	text, err = quiet(t, func() error { return cmdPlan(append(args, "-format", "json")) })
	if err != nil || json.Unmarshal([]byte(text), &tl) != nil || len(tl.Nodes) != 2 {
		t.Errorf("json plan: %v", err)
	}
}

func TestRunAndBaselineRefuseWithoutContext(t *testing.T) {
	// No -context: preflight must stop before any command is run, so this
	// is safe on a machine with a cluster.
	for _, baseline := range []bool{false, true} {
		err := cmdRun([]string{"-profile", "drone-fleet", "-duration", "10m", "-node-names", "a,b", "-out", t.TempDir()}, baseline)
		if err == nil || !strings.Contains(err.Error(), "kubectl context is required") {
			t.Errorf("baseline=%v: %v", baseline, err)
		}
	}
}

// Scoring a run again from the files in its own directory must not replace
// that directory's result, and must never write the records back onto the
// file they were read from.
func TestScoreDoesNotOverwriteTheRun(t *testing.T) {
	src, _ := scoreFixture(t)
	// The default run directory is relative to the working directory.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	runDir := filepath.Join(stateDir, "runs", "r1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile := func(from, to string) []byte {
		b, err := os.ReadFile(filepath.Join(src, from))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, to), b, 0o644); err != nil {
			t.Fatal(err)
		}
		return b
	}
	records := copyFile("recs.jsonl", "records.jsonl") // holds a record of another run, which -run filters out
	copyFile("applied.json", "applied.json")
	if err := os.WriteFile(filepath.Join(runDir, "run.json"), []byte(`{"id":"the live run"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	unchanged := func(name string, want []byte) {
		t.Helper()
		if got, err := os.ReadFile(filepath.Join(runDir, name)); err != nil || string(got) != string(want) {
			t.Errorf("%s of the run was changed (err %v)", name, err)
		}
	}
	args := []string{"-records", filepath.Join(runDir, "records.jsonl"), "-baseline", filepath.Join(src, "base.jsonl"),
		"-timeline", filepath.Join(src, "tl.json"), "-applied", filepath.Join(runDir, "applied.json"), "-run", "r1"}
	if _, err := quiet(t, func() error { return cmdScore(args) }); err != nil {
		t.Fatal(err)
	}
	unchanged("records.jsonl", records)
	unchanged("run.json", []byte(`{"id":"the live run"}`))
	var rf runFile
	if err := readJSONFile(filepath.Join(stateDir, "runs", "r1-rescored", "run.json"), &rf); err != nil || rf.ID != "r1" {
		t.Errorf("re-score not written next to the run: %v %+v", err, rf)
	}
	// With -out naming the run's own directory the report is replaced, as
	// asked, but the input records stay as they are.
	if _, err := quiet(t, func() error { return cmdScore(append(args, "-out", runDir)) }); err != nil {
		t.Fatal(err)
	}
	unchanged("records.jsonl", records)
	if err := readJSONFile(filepath.Join(runDir, "run.json"), &rf); err != nil || rf.Kind != "score" {
		t.Errorf("run.json with -out: %v %+v", err, rf)
	}
}

// A baseline run that fetched no records is an error; a faulted run that
// fetched none is not.
func TestNoRecordsFetched(t *testing.T) {
	if err := checkFetched("x", 0, true); err == nil || !strings.Contains(err.Error(), "-run-id") || !strings.Contains(err.Error(), `"x"`) {
		t.Errorf("baseline without records: %v", err)
	}
	if err := checkFetched("x", 0, false); err != nil {
		t.Errorf("run without records: %v", err)
	}
	if err := checkFetched("x", 3, true); err != nil {
		t.Errorf("baseline with records: %v", err)
	}
}
