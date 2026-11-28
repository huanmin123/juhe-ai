package playground

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"time"
)

var (
	ErrVideoWorkbenchInvalidUpdate    = errors.New("video workbench update is empty or invalid")
	ErrVideoWorkbenchInvalidOrder     = errors.New("video workbench shot order is not a full permutation")
	ErrVideoWorkbenchSetNotDeletable  = errors.New("video workbench set has active generations")
	ErrVideoWorkbenchShotNotDeletable = errors.New("video workbench shot has active generations")
	ErrVideoWorkbenchGenerationInUse  = errors.New("video workbench generation is referenced by another shot")
	ErrVideoWorkbenchLastVersion      = errors.New("video workbench requires one version")
	ErrVideoWorkbenchVersionActive    = errors.New("video workbench version is active")
)

type VideoWorkbenchSetPatch struct {
	Name               *string
	Brief              *string
	Script             *string
	APIKeyID           *string
	ShotIDs            *[]string
	GenerationSettings *VideoWorkbenchGenerationSettings
	ExpectedUpdatedAt  *int64
}

// UpdateSet applies supplied metadata fields; shot ordering is fixed.
func (s *PGVideoWorkbenchStore) UpdateSet(ctx context.Context, viewerID, setID string, patch VideoWorkbenchSetPatch) (VideoWorkbenchSet, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchSet{}, err
	}
	if !s.available() {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchStoreUnavailable
	}
	if strings.TrimSpace(setID) == "" {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchNotFound
	}
	if patch.ShotIDs != nil {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchInvalidOrder
	}
	if patch.Name == nil && patch.Brief == nil && patch.Script == nil && patch.APIKeyID == nil && patch.ShotIDs == nil && patch.GenerationSettings == nil {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchInvalidUpdate
	}
	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if name == "" || len([]rune(name)) > 100 {
			return VideoWorkbenchSet{}, ErrVideoWorkbenchInvalidUpdate
		}
		patch.Name = &name
	}
	if patch.Brief != nil && (strings.TrimSpace(*patch.Brief) == "" || len([]rune(*patch.Brief)) > 200) {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchInvalidUpdate
	}
	if patch.Script != nil && (strings.TrimSpace(*patch.Script) == "" || len([]rune(*patch.Script)) > 50000) {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchInvalidUpdate
	}
	if patch.APIKeyID != nil && !sanitizeArtifactID(*patch.APIKeyID) {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchInvalidUpdate
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VideoWorkbenchSet{}, err
	}
	defer tx.Rollback()
	if err := lockVideoWorkbenchSet(ctx, tx, viewerID, setID); err != nil {
		return VideoWorkbenchSet{}, err
	}
	if patch.ExpectedUpdatedAt != nil {
		var updatedAt int64
		if err := tx.QueryRowContext(ctx, "SELECT updated_at FROM "+videoWorkbenchSetsTable+" WHERE system_account_id=$1 AND id=$2", viewerID, setID).Scan(&updatedAt); err != nil {
			return VideoWorkbenchSet{}, err
		}
		if updatedAt != *patch.ExpectedUpdatedAt {
			return VideoWorkbenchSet{}, ErrVideoWorkbenchSetChanged
		}
	}
	setClauses := []string{}
	args := []any{viewerID, setID}
	if patch.Name != nil {
		setClauses = append(setClauses, "name=$"+strconv.Itoa(len(args)+1))
		args = append(args, *patch.Name)
	}
	if patch.Brief != nil {
		setClauses = append(setClauses, "brief=$"+strconv.Itoa(len(args)+1))
		args = append(args, *patch.Brief)
	}
	if patch.Script != nil {
		setClauses = append(setClauses, "script=$"+strconv.Itoa(len(args)+1))
		args = append(args, *patch.Script)
	}
	if patch.APIKeyID != nil {
		setClauses = append(setClauses, "api_key_id=$"+strconv.Itoa(len(args)+1))
		args = append(args, *patch.APIKeyID)
	}
	if patch.GenerationSettings != nil {
		raw, err := json.Marshal(patch.GenerationSettings)
		if err != nil {
			return VideoWorkbenchSet{}, err
		}
		setClauses = append(setClauses, "generation_settings=$"+strconv.Itoa(len(args)+1))
		args = append(args, raw)
	}
	now := time.Now().UnixMilli()
	setClauses = append(setClauses, "updated_at=GREATEST(updated_at+1,$"+strconv.Itoa(len(args)+1)+")")
	args = append(args, now)
	if _, err := tx.ExecContext(ctx, "UPDATE "+videoWorkbenchSetsTable+" SET "+strings.Join(setClauses, ",")+" WHERE system_account_id=$1 AND id=$2", args...); err != nil {
		return VideoWorkbenchSet{}, err
	}
	if err := tx.Commit(); err != nil {
		return VideoWorkbenchSet{}, err
	}
	return s.GetSet(ctx, viewerID, setID)
}

func lockVideoWorkbenchSet(ctx context.Context, tx *sql.Tx, viewerID, setID string) error {
	var id string
	err := tx.QueryRowContext(ctx, "SELECT id FROM "+videoWorkbenchSetsTable+" WHERE system_account_id=$1 AND id=$2 FOR UPDATE", viewerID, setID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrVideoWorkbenchNotFound
	}
	return err
}

func (s *PGVideoWorkbenchStore) UpdateShotDraft(ctx context.Context, viewerID, shotID string, input VideoWorkbenchInput) (VideoWorkbenchShot, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchShot{}, err
	}
	if !s.available() {
		return VideoWorkbenchShot{}, ErrVideoWorkbenchStoreUnavailable
	}
	if strings.TrimSpace(shotID) == "" {
		return VideoWorkbenchShot{}, ErrVideoWorkbenchNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VideoWorkbenchShot{}, err
	}
	defer tx.Rollback()
	var setID string
	if err := tx.QueryRowContext(ctx, "SELECT set_id FROM "+videoWorkbenchShotsTable+" WHERE system_account_id=$1 AND id=$2", viewerID, shotID).Scan(&setID); errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchShot{}, ErrVideoWorkbenchNotFound
	} else if err != nil {
		return VideoWorkbenchShot{}, err
	}
	if err := lockVideoWorkbenchSet(ctx, tx, viewerID, setID); err != nil {
		return VideoWorkbenchShot{}, err
	}
	var settingsRaw []byte
	if err := tx.QueryRowContext(ctx, "SELECT generation_settings FROM "+videoWorkbenchSetsTable+" WHERE system_account_id=$1 AND id=$2", viewerID, setID).Scan(&settingsRaw); err != nil {
		return VideoWorkbenchShot{}, err
	}
	settings, err := decodeVideoWorkbenchSettings(settingsRaw)
	if err != nil {
		return VideoWorkbenchShot{}, err
	}
	if err := validateVideoWorkbenchSetFormat(settings); err != nil {
		return VideoWorkbenchShot{}, err
	}
	input = applyVideoWorkbenchSetFormat(input, settings)
	raw, err := json.Marshal(input)
	if err != nil {
		return VideoWorkbenchShot{}, err
	}
	if err := lockAndValidateVideoWorkbenchAssets(ctx, tx, viewerID, setID, input); err != nil {
		return VideoWorkbenchShot{}, err
	}
	now := time.Now().UnixMilli()
	result, err := tx.ExecContext(ctx, "UPDATE "+videoWorkbenchShotsTable+" SET draft_input=$3::jsonb,updated_at=$4 WHERE system_account_id=$1 AND id=$2", viewerID, shotID, string(raw), now)
	if err != nil {
		return VideoWorkbenchShot{}, err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return VideoWorkbenchShot{}, ErrVideoWorkbenchNotFound
	}
	if _, err := tx.ExecContext(ctx, "UPDATE "+videoWorkbenchSetsTable+" SET updated_at=GREATEST(updated_at+1,$3) WHERE system_account_id=$1 AND id=$2", viewerID, setID, now); err != nil {
		return VideoWorkbenchShot{}, err
	}
	if err := tx.Commit(); err != nil {
		return VideoWorkbenchShot{}, err
	}
	return s.readShot(ctx, viewerID, setID, shotID)
}

func (s *PGVideoWorkbenchStore) readShot(ctx context.Context, viewerID, setID, shotID string) (VideoWorkbenchShot, error) {
	var shot VideoWorkbenchShot
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT id,set_id,sort_index,title,script_excerpt,draft_input,latest_generation_id,preferred_generation_id,created_at,updated_at FROM "+videoWorkbenchShotsTable+" WHERE system_account_id=$1 AND set_id=$2 AND id=$3", viewerID, setID, shotID).Scan(&shot.ID, &shot.SetID, &shot.SortIndex, &shot.Title, &shot.ScriptExcerpt, &raw, &shot.LatestGenerationID, &shot.PreferredGenerationID, &shot.CreatedAt, &shot.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchShot{}, ErrVideoWorkbenchNotFound
	}
	if err != nil {
		return VideoWorkbenchShot{}, err
	}
	if err := json.Unmarshal(raw, &shot.Input); err != nil {
		return VideoWorkbenchShot{}, err
	}
	shot.Generations, err = s.listShotGenerations(ctx, viewerID, shotID)
	return shot, err
}

func (s *PGVideoWorkbenchStore) DeleteSet(ctx context.Context, viewerID, setID string) error {
	if err := validateArtifactViewer(viewerID); err != nil {
		return err
	}
	if !s.available() {
		return ErrVideoWorkbenchStoreUnavailable
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockVideoWorkbenchSet(ctx, tx, viewerID, setID); err != nil {
		return err
	}
	var active int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+videoWorkbenchGenerationsTable+" WHERE system_account_id=$1 AND set_id=$2 AND status IN ('submitting','submission_unknown','queued','running')", viewerID, setID).Scan(&active); err != nil {
		return err
	}
	if active > 0 {
		return ErrVideoWorkbenchSetNotDeletable
	}
	if _, err := tx.ExecContext(ctx, "UPDATE "+videoWorkbenchDedupTable+" SET deleted=true WHERE system_account_id=$1 AND target_set_id=$2", viewerID, setID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM "+videoWorkbenchSetsTable+" WHERE system_account_id=$1 AND id=$2", viewerID, setID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrVideoWorkbenchNotFound
	}
	return tx.Commit()
}

func (s *PGVideoWorkbenchStore) DeleteShot(ctx context.Context, viewerID, shotID string) error {
	if err := validateArtifactViewer(viewerID); err != nil {
		return err
	}
	if !s.available() {
		return ErrVideoWorkbenchStoreUnavailable
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var setID string
	if err := tx.QueryRowContext(ctx, "SELECT set_id FROM "+videoWorkbenchShotsTable+" WHERE system_account_id=$1 AND id=$2", viewerID, shotID).Scan(&setID); errors.Is(err, sql.ErrNoRows) {
		return ErrVideoWorkbenchNotFound
	} else if err != nil {
		return err
	}
	if err := lockVideoWorkbenchSet(ctx, tx, viewerID, setID); err != nil {
		return err
	}
	var active int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+videoWorkbenchGenerationsTable+" WHERE system_account_id=$1 AND shot_id=$2 AND status IN ('submitting','submission_unknown','queued','running')", viewerID, shotID).Scan(&active); err != nil {
		return err
	}
	if active > 0 {
		return ErrVideoWorkbenchShotNotDeletable
	}
	generationIDs := map[string]struct{}{}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM "+videoWorkbenchGenerationsTable+" WHERE system_account_id=$1 AND shot_id=$2", viewerID, shotID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		generationIDs[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if referenced, err := videoWorkbenchTailReferenceExists(ctx, tx, viewerID, setID, shotID, generationIDs); err != nil {
		return err
	} else if referenced {
		return ErrVideoWorkbenchGenerationInUse
	}
	if _, err := tx.ExecContext(ctx, "UPDATE "+videoWorkbenchDedupTable+" SET deleted=true WHERE system_account_id=$1 AND target_shot_id=$2", viewerID, shotID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM "+videoWorkbenchShotsTable+" WHERE system_account_id=$1 AND set_id=$2 AND id=$3", viewerID, setID, shotID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrVideoWorkbenchNotFound
	}
	if _, err := tx.ExecContext(ctx, "UPDATE "+videoWorkbenchSetsTable+" SET updated_at=GREATEST(updated_at+1,$3) WHERE system_account_id=$1 AND id=$2", viewerID, setID, time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteVideoVersion retains a tombstone so version numbers and idempotency keys are never reused.
func (s *PGVideoWorkbenchStore) DeleteVideoVersion(ctx context.Context, viewerID, generationID string) error {
	if err := validateArtifactViewer(viewerID); err != nil {
		return err
	}
	if !s.available() {
		return ErrVideoWorkbenchStoreUnavailable
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var setID, shotID string
	if err = tx.QueryRowContext(ctx, `SELECT set_id,shot_id FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND id=$2 AND status<>'deleted'`, viewerID, generationID).Scan(&setID, &shotID); errors.Is(err, sql.ErrNoRows) {
		return ErrVideoWorkbenchNotFound
	} else if err != nil {
		return err
	}
	if err = lockVideoWorkbenchSet(ctx, tx, viewerID, setID); err != nil {
		return err
	}
	var status string
	var deletedSnapshot []byte
	if err = tx.QueryRowContext(ctx, `SELECT status,request_snapshot_json FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND id=$2 AND status<>'deleted' FOR UPDATE`, viewerID, generationID).Scan(&status, &deletedSnapshot); errors.Is(err, sql.ErrNoRows) {
		return ErrVideoWorkbenchNotFound
	} else if err != nil {
		return err
	}
	if status == "submitting" || status == "submission_unknown" || status == "queued" || status == "running" {
		return ErrVideoWorkbenchVersionActive
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND shot_id=$2 AND status<>'deleted'`, viewerID, shotID).Scan(&count); err != nil {
		return err
	}
	if count <= 1 {
		return ErrVideoWorkbenchLastVersion
	}
	if referenced, refErr := videoWorkbenchTailReferenceExists(ctx, tx, viewerID, setID, shotID, map[string]struct{}{generationID: {}}); refErr != nil {
		return refErr
	} else if referenced {
		return ErrVideoWorkbenchGenerationInUse
	}
	var fallback string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND shot_id=$2 AND id<>$3 AND status<>'deleted' ORDER BY attempt_no DESC LIMIT 1`, viewerID, shotID, generationID).Scan(&fallback); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+videoWorkbenchDedupTable+` SET deleted=true WHERE system_account_id=$1 AND generation_id=$2`, viewerID, generationID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM juhe_business.playground_video_tail_frames WHERE system_account_id=$1 AND generation_id=$2`, viewerID, generationID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM juhe_business.playground_video_artifacts WHERE system_account_id=$1 AND generation_id=$2`, viewerID, generationID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+videoWorkbenchGenerationsTable+` SET status='deleted',request_snapshot_json='{}'::jsonb,input_tail_mime='',input_tail_data=''::bytea,error_message='',updated_at=$3 WHERE system_account_id=$1 AND id=$2`, viewerID, generationID, time.Now().UnixMilli()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+videoWorkbenchShotsTable+` SET latest_generation_id=CASE WHEN latest_generation_id=$3 THEN $4 ELSE latest_generation_id END,preferred_generation_id=CASE WHEN preferred_generation_id=$3 OR (preferred_generation_id='' AND latest_generation_id=$3) THEN $4 ELSE preferred_generation_id END,updated_at=$5 WHERE system_account_id=$1 AND id=$2`, viewerID, shotID, generationID, fallback, time.Now().UnixMilli()); err != nil {
		return err
	}
	// 草稿回退按用户可编辑字段比较：版本经 generate 启动后快照会被富化
	// （HTTP 层补 Params.ReturnLastFrame，落库前补 AssetSnapshots），JSONB
	// 全等不再成立。只有草稿仍等于被删版本输入时才同步为回退版本输入的
	// 快照；用户手改过的独立草稿保留。口径与 CreateVideoVersion 保存版本
	// 时"草稿同步为版本输入"一致。
	var draftRaw, currentSnapshot []byte
	err = tx.QueryRowContext(ctx, `SELECT s.draft_input,g.request_snapshot_json FROM `+videoWorkbenchShotsTable+` s JOIN `+videoWorkbenchGenerationsTable+` g ON g.system_account_id=s.system_account_id AND g.id=COALESCE(NULLIF(s.preferred_generation_id,''),s.latest_generation_id) AND g.status<>'deleted' WHERE s.system_account_id=$1 AND s.id=$2`, viewerID, shotID).Scan(&draftRaw, &currentSnapshot)
	if err == nil {
		var draftInput, deletedInput, rollbackInput VideoWorkbenchInput
		if err = json.Unmarshal(draftRaw, &draftInput); err != nil {
			return err
		}
		if err = json.Unmarshal(deletedSnapshot, &deletedInput); err != nil {
			return err
		}
		if err = json.Unmarshal(currentSnapshot, &rollbackInput); err != nil {
			return err
		}
		if draftMatchesVersionInput(draftInput, deletedInput) {
			if _, err = tx.ExecContext(ctx, `UPDATE `+videoWorkbenchShotsTable+` SET draft_input=$3::jsonb WHERE system_account_id=$1 AND id=$2`, viewerID, shotID, string(currentSnapshot)); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+videoWorkbenchSetsTable+` SET updated_at=GREATEST(updated_at+1,$3) WHERE system_account_id=$1 AND id=$2`, viewerID, setID, time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

// draftMatchesVersionInput 判断分镜草稿是否仍等于版本输入的用户可编辑字段。
// 版本启动时快照被富化：HTTP 层按模型能力补 Params.ReturnLastFrame，落库前
// 补 AssetSnapshots；两者不来自用户编辑，比较前归一，保持与 CreateVideoVersion
// 保存版本时草稿同步为版本输入的口径一致。
func draftMatchesVersionInput(draft, version VideoWorkbenchInput) bool {
	draft.Params.ReturnLastFrame = false
	version.Params.ReturnLastFrame = false
	draft.AssetSnapshots = nil
	version.AssetSnapshots = nil
	return reflect.DeepEqual(draft, version)
}

func videoWorkbenchTailReferenceExists(ctx context.Context, tx *sql.Tx, viewerID, setID, shotID string, generationIDs map[string]struct{}) (bool, error) {
	if len(generationIDs) == 0 {
		return false, nil
	}
	check := func(rows *sql.Rows) (bool, error) {
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return false, err
			}
			var doc struct {
				Inputs struct {
					FirstFrame struct {
						SourceGenerationID string `json:"sourceGenerationId"`
					} `json:"firstFrame"`
				} `json:"inputs"`
			}
			if json.Unmarshal(raw, &doc) == nil {
				if _, ok := generationIDs[doc.Inputs.FirstFrame.SourceGenerationID]; ok {
					return true, nil
				}
			}
		}
		return false, rows.Err()
	}
	rows, err := tx.QueryContext(ctx, "SELECT draft_input FROM "+videoWorkbenchShotsTable+" WHERE system_account_id=$1 AND set_id=$2 AND id<>$3", viewerID, setID, shotID)
	if err != nil {
		return false, err
	}
	if found, err := check(rows); err != nil || found {
		return found, err
	}
	rows, err = tx.QueryContext(ctx, "SELECT g.request_snapshot_json FROM "+videoWorkbenchGenerationsTable+" g WHERE g.system_account_id=$1 AND g.set_id=$2 AND g.shot_id<>$3 AND (g.status IN ('pending','submitting','submission_unknown','queued','running') OR (g.status='completed' AND NOT EXISTS (SELECT 1 FROM juhe_business.playground_video_artifacts a WHERE a.system_account_id=g.system_account_id AND a.generation_id=g.id)))", viewerID, setID, shotID)
	if err != nil {
		return false, err
	}
	return check(rows)
}

func (s *PGVideoWorkbenchStore) CreateVideoVersion(ctx context.Context, viewerID, shotID, requestID, hash string, input VideoWorkbenchInput, titles ...*string) (VideoWorkbenchGeneration, error) {
	var title *string
	if len(titles) > 0 && titles[0] != nil {
		trimmed := strings.TrimSpace(*titles[0])
		if trimmed == "" || len([]rune(trimmed)) > 120 {
			return VideoWorkbenchGeneration{}, ErrVideoWorkbenchInvalidUpdate
		}
		title = &trimmed
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if !s.available() {
		return VideoWorkbenchGeneration{}, ErrVideoWorkbenchStoreUnavailable
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, viewerID+":"+requestID); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	var oldHash, oldShot, oldID string
	var deleted bool
	err = tx.QueryRowContext(ctx, `SELECT request_hash,target_shot_id,generation_id,deleted FROM `+videoWorkbenchDedupTable+` WHERE system_account_id=$1 AND request_id=$2`, viewerID, requestID).Scan(&oldHash, &oldShot, &oldID, &deleted)
	if err == nil {
		if oldHash != hash || oldShot != shotID {
			return VideoWorkbenchGeneration{}, ErrVideoWorkbenchIdempotencyConflict
		}
		if deleted {
			return VideoWorkbenchGeneration{}, ErrVideoWorkbenchTargetDeleted
		}
		return scanVideoWorkbenchGeneration(tx.QueryRowContext(ctx, `SELECT system_account_id,id,set_id,shot_id,attempt_no,request_id,request_hash,request_snapshot_json,status,media_job_id,error_message,created_at,updated_at,completed_at,last_known_status,tracking_state,tracking_error FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND id=$2`, viewerID, oldID))
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchGeneration{}, err
	}
	var setID string
	if err = tx.QueryRowContext(ctx, `SELECT set_id FROM `+videoWorkbenchShotsTable+` WHERE system_account_id=$1 AND id=$2`, viewerID, shotID).Scan(&setID); errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchGeneration{}, ErrVideoWorkbenchNotFound
	} else if err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if err = lockVideoWorkbenchSet(ctx, tx, viewerID, setID); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	var settingsRaw []byte
	if err = tx.QueryRowContext(ctx, `SELECT generation_settings FROM `+videoWorkbenchSetsTable+` WHERE system_account_id=$1 AND id=$2`, viewerID, setID).Scan(&settingsRaw); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	settings, err := decodeVideoWorkbenchSettings(settingsRaw)
	if err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if err = validateVideoWorkbenchSetFormat(settings); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	input = applyVideoWorkbenchSetFormat(input, settings)
	if err = lockAndValidateVideoWorkbenchAssets(ctx, tx, viewerID, setID, input); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	now := time.Now().UnixMilli()
	version, err := insertPendingVideoVersion(ctx, tx, viewerID, setID, shotID, input, now)
	if err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	// 保存新版本即更新分镜草稿，草稿始终代表最近一次保存的编辑态。
	rawDraft, err := json.Marshal(input)
	if err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+videoWorkbenchShotsTable+` SET draft_input=$3::jsonb WHERE system_account_id=$1 AND id=$2`, viewerID, shotID, string(rawDraft)); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if title != nil {
		if _, err = tx.ExecContext(ctx, `UPDATE `+videoWorkbenchShotsTable+` SET title=$3 WHERE system_account_id=$1 AND id=$2`, viewerID, shotID, *title); err != nil {
			return VideoWorkbenchGeneration{}, err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO `+videoWorkbenchDedupTable+` (system_account_id,request_id,request_hash,target_set_id,target_shot_id,generation_id,created_at) VALUES($1,$2,$3,$4,$5,$6,$7)`, viewerID, requestID, hash, setID, shotID, version.ID, now); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+videoWorkbenchSetsTable+` SET updated_at=GREATEST(updated_at+1,$3) WHERE system_account_id=$1 AND id=$2`, viewerID, setID, now); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if err = tx.Commit(); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	return version, nil
}
