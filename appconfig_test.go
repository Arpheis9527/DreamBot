package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitizeGroup(t *testing.T) {
	cases := []struct{ in, want string }{
		{"账号组A", "账号组A"},
		{"a/b", "a_b"},
		{"a:b", "a_b"},
		{"", defaultGroupName},
		{"   ", defaultGroupName},
		{"..", defaultGroupName},
		{"a b", "a b"},
	}
	for _, c := range cases {
		if got := sanitizeGroup(c.in); got != c.want {
			t.Errorf("sanitizeGroup(%q)=%q want %q", c.in, got, c.want)
		}
	}
	long := strings.Repeat("组", 60)
	if got := sanitizeGroup(long); len([]rune(got)) != 40 {
		t.Errorf("long name should be cut to 40 runes, got %d", len([]rune(got)))
	}
}

func TestGroupVaultPath(t *testing.T) {
	root := filepath.Join("C:\\", "data")
	got := groupVaultPath(root, "账号组A")
	want := filepath.Join(root, "账号组A", "keys.json")
	if got != want {
		t.Fatalf("groupVaultPath=%q want %q", got, want)
	}
}

func TestPrepHygiene(t *testing.T) {
	// ensure no control chars survive
	for _, bad := range []string{"a\x00b", "x\ty"} {
		got := sanitizeGroup(bad)
		if strings.ContainsAny(got, "\x00\t") {
			t.Errorf("sanitizeGroup(%q) still has control chars: %q", bad, got)
		}
	}
}
