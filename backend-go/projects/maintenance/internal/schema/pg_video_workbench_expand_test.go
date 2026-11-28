package schema

import (
	"context"
	"database/sql"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestPostgresVideoWorkbenchExpandPreservesExistingRows(t *testing.T) {
	database := pgtestkit.NewTestDatabase(t)
	ctx := context.Background()
	tx, err := database.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE SCHEMA juhe_business; SET LOCAL search_path TO juhe_business`); err != nil {
		t.Fatal(err)
	}
	apply := func(tx *sql.Tx, sources ...string) {
		t.Helper()
		for _, statement := range postgresSchemaStatements {
			for _, source := range sources {
				if statement.Source == source {
					if _, err := tx.ExecContext(ctx, statement.SQL); err != nil {
						t.Fatalf("apply %s: %v", source, err)
					}
				}
			}
		}
	}
	apply(tx, "playground-video-workbench")
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO playground_video_sets(system_account_id,id,name,brief,script,created_at,updated_at)
			VALUES('viewer','set','old project','old brief','old script',1,1);
		INSERT INTO playground_video_assets(system_account_id,id,set_id,category,label,mime_type,data,byte_size,checksum,created_at)
			VALUES('viewer','asset','set','image','old asset','image/jpeg',decode('abcd','hex'),2,'checksum',1);
		INSERT INTO playground_video_shots(system_account_id,id,set_id,sort_index,draft_input,latest_generation_id,created_at,updated_at)
			VALUES('viewer','shot','set',0,'{}','generation',1,1);
		INSERT INTO playground_video_generations(system_account_id,id,set_id,shot_id,attempt_no,request_id,request_hash,request_snapshot_json,status,media_job_id,created_at,updated_at)
			VALUES('viewer','generation','set','shot',1,'request','hash','{}','completed','upstream-job',1,1);
	`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		apply(tx, "playground-video-workbench-storyboard", "playground-video-workbench-artifacts", "playground-video-generation-settings")
	}
	var preserved bool
	if err := tx.QueryRowContext(ctx, `
		SELECT s.name='old project' AND s.brief='old brief' AND s.script='old script' AND s.api_key_id='' AND s.generation_settings IS NULL
			AND a.label='old asset' AND a.description='' AND NOT a.archived AND a.data=decode('abcd','hex')
			AND sh.latest_generation_id=g.id AND sh.title='' AND sh.script_excerpt='' AND sh.preferred_generation_id=''
			AND g.status='completed' AND g.media_job_id='upstream-job' AND g.input_tail_data=''::bytea
		FROM playground_video_sets s
		JOIN playground_video_assets a ON (a.system_account_id,a.set_id)=(s.system_account_id,s.id)
		JOIN playground_video_shots sh ON (sh.system_account_id,sh.set_id)=(s.system_account_id,s.id)
		JOIN playground_video_generations g ON (g.system_account_id,g.shot_id)=(sh.system_account_id,sh.id)
	`).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("legacy workbench rows not preserved: preserved=%v err=%v", preserved, err)
	}
}
