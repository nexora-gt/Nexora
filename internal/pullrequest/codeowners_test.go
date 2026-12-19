package pullrequest

import "testing"

func TestCodeOwnersRules(t *testing.T) {
	rules := parseCodeOwners("# comment\n*.go @alice\n/internal/** @bob\n")
	if got := ownersForPath(rules, "cmd/main.go"); len(got) != 1 || got[0] != "@alice" {
		t.Fatalf("go owner = %v", got)
	}
	if got := ownersForPath(rules, "README.md"); len(got) != 0 {
		t.Fatalf("md owner = %v", got)
	}
}
