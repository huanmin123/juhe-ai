package proxyresolve

import "testing"

func candidate(id string, priority, weight int, testStatus string) Candidate {
	return Candidate{
		Member:  Member{ProfileID: id, Priority: priority, Weight: weight, Enabled: true},
		Profile: Profile{ID: id, Enabled: true, TestStatus: testStatus},
	}
}

func TestSelectRoundRobin(t *testing.T) {
	candidates := []Candidate{
		candidate("a", 0, 1, "passed"),
		candidate("b", 1, 1, "passed"),
		candidate("c", 2, 1, "passed"),
	}
	selected, ok := SelectMember("round_robin", candidates, map[string]int{"a": 2, "b": 2, "c": 1})
	if !ok || selected.Profile.ID != "c" {
		t.Fatalf("round_robin selected %v, want c", selected.Profile.ID)
	}
}

func TestSelectRoundRobinTiePriority(t *testing.T) {
	candidates := []Candidate{
		candidate("b", 1, 1, "passed"),
		candidate("a", 1, 1, "passed"),
	}
	selected, ok := SelectMember("round_robin", candidates, map[string]int{"a": 1, "b": 1})
	if !ok || selected.Profile.ID != "a" {
		t.Fatalf("tie selected %v, want a (profile id tie-break)", selected.Profile.ID)
	}
}

func TestSelectWeighted(t *testing.T) {
	candidates := []Candidate{
		candidate("a", 0, 1, "passed"),
		candidate("b", 1, 2, "passed"),
		candidate("c", 2, 1, "passed"),
	}
	selected, ok := SelectMember("weighted", candidates, map[string]int{"a": 2, "b": 4, "c": 2})
	if !ok || selected.Profile.ID != "a" {
		t.Fatalf("weighted tie selected %v, want a", selected.Profile.ID)
	}
	selected, ok = SelectMember("weighted", candidates, map[string]int{"a": 2, "b": 3, "c": 2})
	if !ok || selected.Profile.ID != "b" {
		t.Fatalf("weighted ratio selected %v, want b", selected.Profile.ID)
	}
}

func TestSelectSkipsFailedAndDisabled(t *testing.T) {
	candidates := []Candidate{
		candidate("a", 0, 1, "failed"),
		{Member: Member{ProfileID: "b", Priority: 1, Weight: 1, Enabled: true}, Profile: Profile{ID: "b", Enabled: false, TestStatus: "passed"}},
		candidate("c", 2, 1, "warning"),
	}
	selected, ok := SelectMember("round_robin", candidates, nil)
	if !ok || selected.Profile.ID != "c" {
		t.Fatalf("selected %v, want c", selected.Profile.ID)
	}
	if _, ok := SelectMember("round_robin", candidates[:2], nil); ok {
		t.Fatal("expected no assignable member")
	}
}

func TestSelectFailedUnassignableButUnknownAndWarningAssignable(t *testing.T) {
	for _, status := range []string{"", "unknown", "warning", "passed"} {
		c := candidate("a", 0, 1, status)
		selected, ok := SelectMember("round_robin", []Candidate{c}, nil)
		if !ok || selected.Profile.ID != "a" {
			t.Fatalf("status %q should be assignable", status)
		}
	}
	failed := candidate("a", 0, 1, "failed")
	if _, ok := SelectMember("round_robin", []Candidate{failed}, nil); ok {
		t.Fatal("failed must not be assignable")
	}
}
