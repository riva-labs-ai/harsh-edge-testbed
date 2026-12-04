package miniyaml

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseNested(t *testing.T) {
	doc := `# header comment
name: orbit-leo
description: "Short passes: eclipses # not a comment"
seed: 42
link:
  mode: windows   # trailing comment
  up:
    delay_ms: 40.5
    lossy: true
power:
empty: null
`
	got, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"name":        "orbit-leo",
		"description": "Short passes: eclipses # not a comment",
		"seed":        42.0,
		"link": map[string]any{
			"mode": "windows",
			"up":   map[string]any{"delay_ms": 40.5, "lossy": true},
		},
		"power": nil,
		"empty": nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
}

func TestRejectsUnsupported(t *testing.T) {
	cases := map[string]string{
		"a:\n  - 1\n":         "lists are not supported",
		"a: [1, 2]\n":         "unsupported YAML syntax",
		"a: 1\n---\nb: 2\n":   "multiple documents",
		"a:\n\tb: 1\n":        "tabs are not allowed",
		"a: 1\na: 2\n":        "duplicate key",
		"a:\n  b: 1\n c: 2\n": "unexpected indentation",
		"just some words\n":   "expected \"key: value\"",
		"a: |\n":              "unsupported YAML syntax",
	}
	for doc, want := range cases {
		_, err := Parse([]byte(doc))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want error containing %q", doc, err, want)
		}
	}
}

// Only the lowercase words true and false are booleans. Other spellings stay
// strings, so a typed field that expects a boolean rejects them.
func TestBooleans(t *testing.T) {
	got, err := Parse([]byte("a: true\nb: false   # comment\nc: True\nd: yes\ne: \"true\"\nf: 'false'\ng: 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"a": true, "b": false, "c": "True", "d": "yes", "e": "true", "f": "false", "g": 1.0}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
}
