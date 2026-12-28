package accounts

import (
	"context"
	"testing"
)

func TestModelHealthPageActivityDoesNotMixPaths(t *testing.T) {
	key := ModelActivityPath{"m", "chat_completions", "vendor-m", "chat_sse"}
	items := []modelHealthModelItem{{Model: "m", Paths: []modelHealthPath{
		{Mode: "chat_sse", Status: "isolated", activityKey: key},
		{Mode: "chat_json", Status: "normal"},
		{Mode: "responses_sse", Status: "isolated", RecoveryStatus: "disabled"},
	}}, {Model: "other", Paths: []modelHealthPath{{Status: "unverified"}}}}
	used, eligible := "2026-12-27T00:00:00Z", "2026-12-27T00:01:00Z"
	s := &Store{}
	s.SetModelActivityReader(func(_ context.Context, id string, revision int64, models []string, paths []ModelActivityPath) (ModelActivity, error) {
		if id != "src" || revision != 5 || len(models) != 2 || models[0] != "m" || models[1] != "other" || len(paths) != 1 || paths[0] != key {
			t.Fatalf("scope %s %d models=%v paths=%+v", id, revision, models, paths)
		}
		return ModelActivity{Used: map[string]string{"m": used}, Schedule: map[ModelActivityPath]RecoverySchedule{key: {Status: "waiting", EligibleAt: &eligible}}}, nil
	})
	if err := s.populateActivity(t.Context(), "src", 5, items); err != nil {
		t.Fatal(err)
	}
	p := items[0].Paths
	if items[0].LastUsedAt == nil || *items[0].LastUsedAt != used || items[1].LastUsedAt != nil || p[0].RetryEligibleAt != &eligible || p[0].RecoveryStatus != "waiting" || p[1].RecoveryStatus != "" || p[2].RecoveryStatus != "disabled" {
		t.Fatalf("unexpected activity: %+v", items)
	}
}

func TestModelHealthPageActivitySkipsReaderWithoutEligibleIsolation(t *testing.T) {
	s := &Store{}
	s.SetModelActivityReader(func(context.Context, string, int64, []string, []ModelActivityPath) (ModelActivity, error) {
		t.Fatal("activity reader should not run without an eligible isolated path")
		return ModelActivity{}, nil
	})
	items := []modelHealthModelItem{{
		Model: "m",
		Paths: []modelHealthPath{
			{Status: "normal"},
			{Status: "unverified"},
			{Status: "isolated", RecoveryStatus: "disabled"},
		},
	}}
	if err := s.populateActivity(t.Context(), "src", 5, items); err != nil {
		t.Fatal(err)
	}
}
