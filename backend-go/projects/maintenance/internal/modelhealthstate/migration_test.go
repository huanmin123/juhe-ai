package modelhealthstate

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

func TestRevision54MetadataAndSchemaSources(t *testing.T) {
	if Revision54 != 54 || StepID54 != "account-model-health-state" || ImplVersion != 1 {
		t.Fatalf("unexpected revision 54 metadata: %d %s %d", Revision54, StepID54, ImplVersion)
	}
	statements, err := sourceStatements()
	if err != nil {
		t.Fatal(err)
	}
	if len(statements) != 4 {
		t.Fatalf("revision 54 statement count = %d, want 4", len(statements))
	}
	joined := statements[0] + statements[1] + statements[2] + statements[3]
	for _, fragment := range []string{"account_model_health_states", "purpose", "config_revision", "health_writeback"} {
		if !contains(joined, fragment) {
			t.Fatalf("revision 54 schema missing %q", fragment)
		}
	}
	if len(schema.SchemaStatementSQLsBySource("account-model-health-states")) != 1 {
		t.Fatal("health state source must have exactly one statement")
	}
}

func contains(value, fragment string) bool {
	for i := 0; i+len(fragment) <= len(value); i++ {
		if value[i:i+len(fragment)] == fragment {
			return true
		}
	}
	return false
}
