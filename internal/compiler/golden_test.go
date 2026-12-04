package compiler

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite the golden timelines in testdata/v01 (only to add a new case; existing files must never change)")

// goldenCases are the runs whose timelines were captured before the model
// section existed. testdata/v01/<profile>.yaml are copies of the built-in
// profiles as they were then, without model or model_file_share_pct.
var goldenCases = []struct {
	nodes int
	hours float64
	seed  uint64 // 0 keeps the profile's seed
	scale float64
}{
	{nodes: 3, hours: 6, scale: 1},
	{nodes: 4, hours: 72, seed: 7, scale: 10},
	{nodes: 1, hours: 240, seed: 12345, scale: 2.5},
}

// A profile without the model section and without model_file_share_pct must
// compile to exactly the timeline it gave before those were added.
func TestProfilesWithoutModelMatchGolden(t *testing.T) {
	for _, name := range []string{"drone-fleet", "orbit-leo", "remote-site"} {
		data, err := os.ReadFile(filepath.Join("testdata", "v01", name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range goldenCases {
			p, err := profile.Parse(data)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if c.seed != 0 {
				p.Seed = c.seed
			}
			p.TimeScale = c.scale
			tl, err := Compile(p, NodeNames(c.nodes), c.hours*3600)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			got, err := json.MarshalIndent(tl, "", " ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			file := filepath.Join("testdata", "v01", fmt.Sprintf("%s.n%d.h%g.seed%d.x%g.golden.json", name, c.nodes, c.hours, p.Seed, c.scale))
			if *updateGolden {
				if err := os.WriteFile(file, got, 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s: timeline differs from %s", name, file)
			}
		}
	}
}
