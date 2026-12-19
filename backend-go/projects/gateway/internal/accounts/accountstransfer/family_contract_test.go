package accountstransfer

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

func TestFamilyExportViewAllPages(t *testing.T) {
	for _, flat := range []bool{false, true} {
		scope := accountscore.AccessScope{ViewerID: "owner"}
		calls := 0
		s := &Service{deps: Deps{
			StatusQueryValue:      func(s string) string { return s },
			SchedulableQueryValue: func(s string) string { return s },
			ListExportPage: func(_ context.Context, access accountscore.AccessScope, options accountscore.ListOptions) ([]string, bool, error) {
				calls++
				if access.ViewerID != scope.ViewerID || options.FlatFamilyView != flat || options.Page != calls || options.Keyword != "sample" {
					t.Fatalf("wrong export options: %+v", options)
				}
				return []string{"account"}, calls == 1, nil
			},
		}}
		ids, err := s.CollectExportIDs(context.Background(), map[string]any{"keyword": "sample"}, scope, flat)
		if err != nil || calls != 2 || len(ids) != 2 {
			t.Fatalf("paging: %v, calls: %d", err, calls)
		}
	}
}

func TestFamilyBatchTargetGuard(t *testing.T) {
	rows := []batchLockedAccount{
		{id: "child", systemAccountID: "owner", configRevision: 1, familyID: sql.NullString{String: "family", Valid: true}},
		{id: "plain", systemAccountID: "owner", configRevision: 2},
	}
	targets := []BatchUpdateTarget{{AccountID: "child", ConfigRevision: 1}, {AccountID: "plain", ConfigRevision: 2}}
	if err := assertLockedAccountsMatchTargets(rows[1:], targets[1:]); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 2} {
		var validation *accountscore.ValidationError
		if err := assertLockedAccountsMatchTargets(rows[:n], targets[:n]); !errors.As(err, &validation) {
			t.Errorf("child must reject the entire batch, got %v", err)
		}
	}
	targets[1].ConfigRevision++
	var conflict *BatchVersionConflictError
	if err := assertLockedAccountsMatchTargets(rows, targets); !errors.As(err, &conflict) {
		t.Fatalf("version check must precede child guard: %v", err)
	}
	rows[1].systemAccountID = "other"
	targets[1].ConfigRevision--
	var access *BatchAccessError
	if err := assertLockedAccountsMatchTargets(rows, targets); !errors.As(err, &access) {
		t.Fatalf("scope check must precede child guard: %v", err)
	}
}
