package qualitytargets

import (
	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"strings"
	"testing"
)

func TestTargetDDL(t *testing.T) {
	ddl := schema.SchemaStatementSQLsBySource(StepID55)
	if len(ddl) != 1 || !strings.Contains(ddl[0], "UNIQUE (account_id, model, protocol)") || !strings.Contains(ddl[0], "CHECK (penalty_action='quality_isolate')") {
		t.Fatalf("unexpected revision 55 DDL: %v", ddl)
	}
	for _, col := range contracts.BusinessSchema["model_quality_targets"].Columns {
		if !strings.Contains(ddl[0], " "+col+" ") {
			t.Errorf("missing %s", col)
		}
	}
}
