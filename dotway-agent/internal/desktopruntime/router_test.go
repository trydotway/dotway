package desktopruntime

import "testing"

func TestSelectCandidateSameOrNarrowerScopeOnly(t *testing.T) {
	got, err := SelectCandidate("scope-a", ScopeWindow, []Candidate{
		{ID: "wide", ScopeToken: "scope-a", Scope: ScopeDisplay, Available: true},
		{ID: "wrong", ScopeToken: "scope-b", Scope: ScopeRegion, Available: true},
		{ID: "narrow", ScopeToken: "scope-a", Scope: ScopeRegion, Available: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "narrow" {
		t.Fatalf("got %#v", got)
	}
}

func TestSelectCandidateDenialAndProtectionStopFallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    Candidate
		cat  string
	}{
		{"denied", Candidate{ID: "first", Denied: true}, "SCOPE_DENIED"},
		{"protected", Candidate{ID: "first", Protected: true}, "PROTECTED_CONTENT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := SelectCandidate("scope-a", ScopeDisplay, []Candidate{
				tc.c,
				{ID: "fallback", ScopeToken: "scope-a", Scope: ScopeRegion, Available: true},
			})
			if err == nil {
				t.Fatal("expected error")
			}
			e, ok := err.(*Error)
			if !ok || e.Category != tc.cat {
				t.Fatalf("err=%#v", err)
			}
		})
	}
}
