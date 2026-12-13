// 父子账户容器 schema（revision 47，AI账户父子账户与多Key容器设计
// §4.1/§4.2/§11.1）的定向形状断言：fresh DDL、幂等补列、外键补挂顺序与
// 两枚索引必须同批存在，避免只改建表却漏掉存量库加法相。
package schema

import (
	"strings"
	"testing"
)

func findAccountFamilyStatement(t *testing.T, needle string) PGStatement {
	t.Helper()
	for _, statement := range postgresSchemaStatements {
		if strings.Contains(statement.SQL, needle) {
			return statement
		}
	}
	t.Fatalf("postgres schema statement containing %q not found", needle)
	return PGStatement{}
}

func postgresStatementPosition(needle string) int {
	for index, statement := range postgresSchemaStatements {
		if strings.Contains(statement.SQL, needle) {
			return index
		}
	}
	return -1
}

func TestAccountFamiliesSchemaContract(t *testing.T) {
	table := findAccountFamilyStatement(t, "CREATE TABLE IF NOT EXISTS account_families (")
	if table.Source != "account-families-table" {
		t.Fatalf("account_families source = %q, want account-families-table", table.Source)
	}
	for _, fragment := range []string{
		"id text PRIMARY KEY",
		"system_account_id text NOT NULL",
		"name text NOT NULL",
		"base_url text NOT NULL",
		"group_id text",
		"account_expires_at text",
		"provider_code text NOT NULL",
		"protocol_family text NOT NULL",
		"connection_preset_code text",
		"capability_domain text NOT NULL DEFAULT 'chat' CHECK (capability_domain IN ('chat','video','audio','image','embedding','rerank'))",
		"shared_config text NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(shared_config::jsonb) = 'object')",
		"family_tier integer NOT NULL DEFAULT 0 CHECK (family_tier >= 0)",
		"super_priority_enabled boolean NOT NULL DEFAULT false",
		"fallback_enabled boolean NOT NULL DEFAULT false",
		"lock_enabled boolean NOT NULL DEFAULT false",
		"config_revision integer NOT NULL DEFAULT 1",
		"deleted_at text",
		"CONSTRAINT account_families_privilege_exclusive_check CHECK (NOT (super_priority_enabled AND fallback_enabled))",
		"FOREIGN KEY (system_account_id) REFERENCES system_accounts(id)",
		"FOREIGN KEY (group_id) REFERENCES groups(id) ON DELETE SET NULL",
	} {
		if !strings.Contains(table.SQL, fragment) {
			t.Fatalf("account_families DDL missing fragment %q", fragment)
		}
	}

	// accounts 建表必须内联 family_id，存量库则由幂等 ALTER 补列；外键必须在
	// account_families 建表之后以守卫 DO 块补挂（accounts 先于父表创建）。
	accountsTable := findAccountFamilyStatement(t, "CREATE TABLE IF NOT EXISTS accounts (")
	if !strings.Contains(accountsTable.SQL, "family_id text,") {
		t.Fatal("accounts CREATE TABLE must inline the nullable family_id column")
	}
	columnStatement := findAccountFamilyStatement(t, "ADD COLUMN IF NOT EXISTS family_id")
	if columnStatement.Source != "account-family-pg-column" {
		t.Fatalf("family_id ALTER source = %q, want account-family-pg-column", columnStatement.Source)
	}
	if !strings.Contains(columnStatement.SQL, "ALTER TABLE accounts ADD COLUMN IF NOT EXISTS family_id text") {
		t.Fatalf("family_id ALTER drifted: %s", columnStatement.SQL)
	}
	fkStatement := findAccountFamilyStatement(t, "accounts_family_id_fk")
	if fkStatement.Source != "account-families-account-fk" {
		t.Fatalf("family FK source = %q, want account-families-account-fk", fkStatement.Source)
	}
	for _, fragment := range []string{
		"to_regclass('juhe_business.account_families') IS NOT NULL",
		"constraint_row.conname = 'accounts_family_id_fk'",
		"ADD CONSTRAINT accounts_family_id_fk FOREIGN KEY (family_id) REFERENCES juhe_business.account_families(id) ON DELETE RESTRICT",
	} {
		if !strings.Contains(fkStatement.SQL, fragment) {
			t.Fatalf("family FK guard missing fragment %q", fragment)
		}
	}

	groupsPosition := postgresStatementPosition("CREATE TABLE IF NOT EXISTS groups (")
	familyPosition := postgresStatementPosition("CREATE TABLE IF NOT EXISTS account_families (")
	columnPosition := postgresStatementPosition("ADD COLUMN IF NOT EXISTS family_id")
	fkPosition := postgresStatementPosition("accounts_family_id_fk")
	if groupsPosition < 0 || familyPosition < 0 || columnPosition < 0 || fkPosition < 0 {
		t.Fatalf("family DDL ordering positions = groups:%d family:%d column:%d fk:%d", groupsPosition, familyPosition, columnPosition, fkPosition)
	}
	if !(groupsPosition < familyPosition && familyPosition < columnPosition && columnPosition < fkPosition) {
		t.Fatalf("family DDL order must be groups < account_families < family_id column < FK, got %d/%d/%d/%d",
			groupsPosition, familyPosition, columnPosition, fkPosition)
	}

	familyIndex := findAccountFamilyStatement(t, "idx_account_families_owner_name_unique_lower")
	if !strings.Contains(familyIndex.SQL, "ON account_families(system_account_id, lower(name)) WHERE deleted_at IS NULL") {
		t.Fatalf("family owner-name unique index drifted: %s", familyIndex.SQL)
	}
	accountsIndex := findAccountFamilyStatement(t, "idx_accounts_family_id")
	if !strings.Contains(accountsIndex.SQL, "ON accounts(family_id) WHERE family_id IS NOT NULL") {
		t.Fatalf("accounts family_id partial index drifted: %s", accountsIndex.SQL)
	}
	for _, statement := range postgresSchemaStatements {
		if isDestructiveDDL(statement.SQL) && strings.Contains(statement.SQL, "account_families") {
			t.Fatalf("family schema batch must stay additive, found destructive statement: %s", statement.SQL)
		}
	}
}
