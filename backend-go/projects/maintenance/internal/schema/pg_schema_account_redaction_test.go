package schema

import (
	"strings"
	"testing"
)

func TestAccountRedactionSchemaContract(t *testing.T) {
	table := findAccountFamilyStatement(t, "CREATE TABLE IF NOT EXISTS accounts (")
	if !strings.Contains(table.SQL, "deleted_data_cleared_at text,") {
		t.Fatal("fresh accounts table must contain nullable deleted_data_cleared_at")
	}
	column := findAccountFamilyStatement(t, "ADD COLUMN IF NOT EXISTS deleted_data_cleared_at")
	if column.SQL != "ALTER TABLE accounts ADD COLUMN IF NOT EXISTS deleted_data_cleared_at text" {
		t.Fatalf("upgrade column drifted: %s", column.SQL)
	}
	index := findAccountFamilyStatement(t, "CREATE INDEX IF NOT EXISTS idx_accounts_deleted_redaction_pending")
	for _, part := range []string{
		"ON accounts(deleted_at ASC, updated_at ASC, id ASC)",
		"WHERE deleted_at IS NOT NULL AND deleted_data_cleared_at IS NULL",
	} {
		if !strings.Contains(index.SQL, part) {
			t.Fatalf("redaction index missing %q: %s", part, index.SQL)
		}
	}
	taskIndex := findAccountFamilyStatement(t, "CREATE INDEX IF NOT EXISTS idx_account_test_tasks_account_id")
	if taskIndex.SQL != "CREATE INDEX IF NOT EXISTS idx_account_test_tasks_account_id ON account_test_tasks(account_id)" {
		t.Fatalf("account test task index drifted: %s", taskIndex.SQL)
	}
	if postgresStatementPosition("ADD COLUMN IF NOT EXISTS deleted_data_cleared_at") >= postgresStatementPosition("CREATE INDEX IF NOT EXISTS idx_accounts_deleted_redaction_pending") {
		t.Fatal("upgrade column must precede index")
	}
}
