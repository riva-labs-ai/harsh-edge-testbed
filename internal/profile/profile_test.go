package profile

import (
	"strings"
	"testing"
)

func TestBuiltinProfilesLoadAndValidate(t *testing.T) {
	names := Builtin()
	if len(names) != 3 {
		t.Fatalf("want 3 built-in profiles, got %v", names)
	}
	for _, n := range names {
		p, err := Load(n)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		if p.Name != n {
			t.Errorf("%s: name field is %q", n, p.Name)
		}
	}
}

func TestUnknownFieldRejected(t *testing.T) {
	_, err := Parse([]byte("name: x\nlink:\n  mode: none\n  perod_s: 10\n"))
	if err == nil {
		t.Fatal("want an error for a misspelled field")
	}
}

func TestValidationMessages(t *testing.T) {
	_, err := Parse([]byte("name: x\nlink:\n  mode: windows\n  period_s: 100\n  window_s: 200\n"))
	if err == nil || !strings.Contains(err.Error(), "window_s must be shorter") {
		t.Fatalf("got %v", err)
	}
	if _, err := Load("no-such-profile"); err == nil {
		t.Fatal("want an error for an unknown profile")
	}
}

const modelDoc = `name: x
link:
  up:
    bandwidth_kbps: 2000
    effective_kbps: 250
corruption:
  bit_flips_per_node_hour: 1
  model_file_share_pct: 25
model:
  size_mb: 400
  updates_per_day: 0.5
  update_at_risk: true
  endpoint: remote
  accelerator_cap_follows_cpu: false
`

func TestModelSectionParses(t *testing.T) {
	p, err := Parse([]byte(modelDoc))
	if err != nil {
		t.Fatal(err)
	}
	want := Model{SizeMB: 400, UpdatesPerDay: 0.5, UpdateAtRisk: true, Endpoint: EndpointRemote}
	if p.Model == nil || *p.Model != want {
		t.Fatalf("model: got %+v, want %+v", p.Model, want)
	}
	if p.Corruption.ModelFileSharePct != 25 || p.Link.Up.EffectiveKbps != 250 {
		t.Fatalf("got share %v, effective_kbps %v", p.Corruption.ModelFileSharePct, p.Link.Up.EffectiveKbps)
	}
}

func TestModelSectionIsOptional(t *testing.T) {
	for _, doc := range []string{"name: x\n", "name: x\nmodel:\n", "name: x\nmodel: null\n"} {
		p, err := Parse([]byte(doc))
		if err != nil {
			t.Fatalf("%q: %v", doc, err)
		}
		if p.Model != nil || p.Corruption.ModelFileSharePct != 0 || p.ModelDownloadS() != 0 {
			t.Errorf("%q: want no model, got %+v", doc, p.Model)
		}
	}
}

func TestModelDefaults(t *testing.T) {
	p, err := Parse([]byte("name: x\nmodel:\n  size_mb: 10\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := Model{SizeMB: 10, Endpoint: EndpointLocal}
	if *p.Model != want {
		t.Fatalf("got %+v, want %+v", *p.Model, want)
	}
}

func TestModelValidation(t *testing.T) {
	const link = "link:\n  up:\n    bandwidth_kbps: 1000\n"
	cases := map[string]string{
		// Unknown and misspelled keys.
		link + "model:\n  size_mb: 10\n  update_at_rsik: true\n": "unknown field",
		link + "model:\n  size_mb: 10\n  accelerator: true\n":    "unknown field",
		"link:\n  up:\n    efective_kbps: 5\n":                   "unknown field",
		"corruption:\n  model_file_share: 5\n":                   "unknown field",
		// Booleans are true or false, nothing else.
		link + "model:\n  size_mb: 10\n  update_at_risk: yes\n":      "update_at_risk",
		link + "model:\n  size_mb: 10\n  update_at_risk: 1\n":        "update_at_risk",
		link + "model:\n  size_mb: 10\n  update_at_risk: \"true\"\n": "update_at_risk",
		link + "model:\n  size_mb: 10\n  update_at_risk: True\n":     "update_at_risk",
		link + "model:\n  size_mb: true\n":                           "size_mb",
		// Ranges.
		"corruption:\n  model_file_share_pct: -1\n":    "model_file_share_pct must be between 0 and 100",
		"corruption:\n  model_file_share_pct: 100.5\n": "model_file_share_pct must be between 0 and 100",
		// A share of flips aimed at a model file needs a model.
		"corruption:\n  model_file_share_pct: 100\n": "model_file_share_pct above 0 needs a model section",
		// Link quality values that the shaper cannot take.
		"link:\n  up:\n    loss_pct: 150\n":                                "up.loss_pct must be between 0 and 100",
		"link:\n  up:\n    loss_pct: -1\n":                                 "up.loss_pct must be between 0 and 100",
		"link:\n  up:\n    delay_ms: -5\n":                                 "must be at least 0",
		"link:\n  up:\n    jitter_ms: -1\n":                                "must be at least 0",
		"link:\n  up:\n    bandwidth_kbps: -3\n":                           "must be at least 0",
		link + "model:\n  updates_per_day: 1\n":                            "size_mb must be above 0",
		link + "model:\n  size_mb: -5\n":                                   "size_mb must be above 0",
		link + "model:\n  size_mb: 10\n  updates_per_day: -1\n":            "updates_per_day must be at least 0",
		link + "model:\n  size_mb: 10\n  endpoint: cloud\n":                "unknown endpoint \"cloud\"",
		link + "model:\n  size_mb: 10\n  update_at_risk: true\n":           "update_at_risk needs updates_per_day above 0",
		"model:\n  size_mb: 10\n  updates_per_day: 1\n":                    "above 0 to compute the download time",
		"link:\n  up:\n    bandwidth_kbps: 100\n    effective_kbps: 200\n": "effective_kbps must be",
		"link:\n  up:\n    effective_kbps: -1\n":                           "effective_kbps must be",
	}
	for doc, want := range cases {
		_, err := Parse([]byte("name: x\n" + doc))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want error containing %q", doc, err, want)
		}
	}
	ok := []string{
		"corruption:\n  model_file_share_pct: 0\n",
		link + "corruption:\n  model_file_share_pct: 100\nmodel:\n  size_mb: 10\n",
		"link:\n  up:\n    delay_ms: 0\n    jitter_ms: 0\n    loss_pct: 100\n    bandwidth_kbps: 0\n",
		link + "model:\n  size_mb: 10\n  updates_per_day: 0\n  update_at_risk: false\n",
		"link:\n  up:\n    effective_kbps: 300\nmodel:\n  size_mb: 10\n  updates_per_day: 2\n  update_at_risk: true\n",
	}
	for _, doc := range ok {
		if _, err := Parse([]byte("name: x\n" + doc)); err != nil {
			t.Errorf("%q: %v", doc, err)
		}
	}
}

func TestModelDownloadS(t *testing.T) {
	p, err := Parse([]byte(modelDoc))
	if err != nil {
		t.Fatal(err)
	}
	if got := p.ModelDownloadS(); got != 400*8000/250.0 {
		t.Errorf("with effective_kbps: got %v", got)
	}
	p.Link.Up.EffectiveKbps = 0
	if got := p.ModelDownloadS(); got != 400*8000/2000.0 {
		t.Errorf("with bandwidth_kbps only: got %v", got)
	}
	p.TimeScale = 50 // a real download is not compressed
	if got := p.ModelDownloadS(); got != 1600 {
		t.Errorf("with a time scale: got %v", got)
	}
}

func TestBuiltinModelValues(t *testing.T) {
	want := map[string]Model{
		"orbit-leo":   {SizeMB: 200, UpdatesPerDay: 0.2, UpdateAtRisk: true, Endpoint: EndpointLocal, AcceleratorCapFollowsCPU: true},
		"drone-fleet": {SizeMB: 150, UpdatesPerDay: 1, UpdateAtRisk: true, Endpoint: EndpointLocal, AcceleratorCapFollowsCPU: true},
		"remote-site": {SizeMB: 400, UpdatesPerDay: 1, UpdateAtRisk: true, Endpoint: EndpointLocal, AcceleratorCapFollowsCPU: true},
	}
	for name, w := range want {
		p, err := Load(name)
		if err != nil {
			t.Fatal(err)
		}
		if p.Model == nil || *p.Model != w {
			t.Errorf("%s: model %+v, want %+v", name, p.Model, w)
		}
		if p.Corruption.ModelFileSharePct != 50 {
			t.Errorf("%s: model_file_share_pct %v", name, p.Corruption.ModelFileSharePct)
		}
	}
}

// The built-in remote-site link was measured: its download time comes from
// the measured TCP throughput, not from the shaper's rate limit.
func TestRemoteSiteUsesMeasuredRate(t *testing.T) {
	p, err := Load("remote-site")
	if err != nil {
		t.Fatal(err)
	}
	up := p.Link.Up
	if up.EffectiveKbps < 530 || up.EffectiveKbps > 750 || up.EffectiveKbps >= up.BandwidthKbps {
		t.Errorf("effective_kbps %v is outside the measured 530 to 750 kbit/s (bandwidth_kbps %v)", up.EffectiveKbps, up.BandwidthKbps)
	}
	if got, want := p.ModelDownloadS(), p.Model.SizeMB*8000/up.EffectiveKbps; got != want || got < 4000 {
		t.Errorf("download time %v s, want %v s", got, want)
	}
}
