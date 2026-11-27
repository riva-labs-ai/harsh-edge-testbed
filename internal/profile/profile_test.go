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
