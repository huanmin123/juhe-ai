package playground

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	videoWorkbenchSetsTable        = "juhe_business.playground_video_sets"
	videoWorkbenchShotsTable       = "juhe_business.playground_video_shots"
	videoWorkbenchGenerationsTable = "juhe_business.playground_video_generations"
	videoWorkbenchDedupTable       = "juhe_business.playground_video_request_dedup"
)

var (
	ErrVideoWorkbenchNotFound            = errors.New("playground video workbench resource not found")
	ErrVideoWorkbenchTargetDeleted       = errors.New("playground video workbench idempotency target deleted")
	ErrVideoWorkbenchIdempotencyConflict = errors.New("playground video workbench idempotency conflict")
	ErrVideoWorkbenchStoreUnavailable    = errors.New("playground video workbench store unavailable")
	ErrVideoWorkbenchTransitionInvalid   = errors.New("playground video workbench status transition invalid")
	ErrVideoWorkbenchInUse               = errors.New("playground video workbench resource in use")
	ErrVideoWorkbenchSetIncomplete       = errors.New("playground video set requires its information and key")
	ErrVideoWorkbenchSetChanged          = errors.New("playground video set changed")
	ErrVideoWorkbenchAdaptiveSet         = errors.New("playground video set requires fixed aspect ratio")
	ErrVideoWorkbenchPreviousIncomplete  = errors.New("previous video workbench shot is incomplete")
	ErrVideoWorkbenchPreviousChanged     = errors.New("previous video workbench shot version changed")
	ErrVideoWorkbenchContinuityConflict  = errors.New("video workbench continuity input conflict")
)

type VideoWorkbenchGeneration struct {
	ID, ViewerID, SetID, ShotID                   string
	AttemptNo                                     int
	RequestID, RequestHash                        string
	Input                                         VideoWorkbenchInput
	Status, MediaJobID, ErrorMessage              string
	CreatedAt, UpdatedAt, CompletedAt             int64
	TrackingState, TrackingError, LastKnownStatus string
}

func validateVideoWorkbenchSetFormat(settings *VideoWorkbenchGenerationSettings) error {
	if settings != nil && settings.AspectRatio == "adaptive" {
		return ErrVideoWorkbenchAdaptiveSet
	}
	return nil
}

type VideoWorkbenchShot struct {
	ID, SetID             string
	Title, ScriptExcerpt  string
	SortIndex             int
	Input                 VideoWorkbenchInput
	LatestGenerationID    string
	PreferredGenerationID string
	CreatedAt, UpdatedAt  int64
	Generations           []VideoWorkbenchGeneration
}

type VideoWorkbenchSet struct {
	ID, Name, Brief, Script, APIKeyID string
	GenerationSettings                *VideoWorkbenchGenerationSettings `json:"generationSettings,omitempty"`
	ShotCount                         int                               `json:"shotCount"`
	CreatedAt, UpdatedAt              int64
	Shots                             []VideoWorkbenchShot
}

type VideoWorkbenchGenerationSettings struct {
	TextModelID         string `json:"textModelId"`
	VideoModelID        string `json:"videoModelId"`
	AspectRatio         string `json:"aspectRatio"`
	Resolution          string `json:"resolution"`
	Audio               *bool  `json:"audio,omitempty"`
	DurationMin         int    `json:"durationMin"`
	DurationMax         int    `json:"durationMax"`
	TargetTotalDuration int    `json:"targetTotalDuration,omitempty"`
}

func applyVideoWorkbenchSetFormat(input VideoWorkbenchInput, settings *VideoWorkbenchGenerationSettings) VideoWorkbenchInput {
	if settings != nil {
		input.Params.AspectRatio = settings.AspectRatio
		input.Params.Resolution = settings.Resolution
	}
	return input
}

func decodeVideoWorkbenchSettings(raw []byte) (*VideoWorkbenchGenerationSettings, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var settings VideoWorkbenchGenerationSettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, err
	}
	return &settings, nil
}

type PGVideoWorkbenchStore struct{ db *sql.DB }

func NewPGVideoWorkbenchStore(db *sql.DB) *PGVideoWorkbenchStore {
	return &PGVideoWorkbenchStore{db: db}
}

func (s *PGVideoWorkbenchStore) available() bool { return s != nil && s.db != nil }

// CreateSet creates an explicitly configured video set for the current viewer.
func (s *PGVideoWorkbenchStore) CreateSet(ctx context.Context, viewerID, name, brief, script, apiKeyID string, settings ...*VideoWorkbenchGenerationSettings) (VideoWorkbenchSet, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchSet{}, err
	}
	if !s.available() {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchStoreUnavailable
	}
	id, err := newArtifactID()
	if err != nil {
		return VideoWorkbenchSet{}, err
	}
	now := time.Now().UnixMilli()
	name, brief, script, apiKeyID = strings.TrimSpace(name), strings.TrimSpace(brief), strings.TrimSpace(script), strings.TrimSpace(apiKeyID)
	if !validVideoWorkbenchSetFields(name, brief, script, apiKeyID) {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchInvalidUpdate
	}
	var generationSettings any
	if len(settings) > 0 && settings[0] != nil {
		generationSettings, err = json.Marshal(settings[0])
		if err != nil {
			return VideoWorkbenchSet{}, err
		}
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO `+videoWorkbenchSetsTable+` (system_account_id,id,name,brief,script,api_key_id,generation_settings,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$8)`, viewerID, id, name, brief, script, apiKeyID, generationSettings, now)
	if err != nil {
		return VideoWorkbenchSet{}, err
	}
	var saved *VideoWorkbenchGenerationSettings
	if len(settings) > 0 {
		saved = settings[0]
	}
	return VideoWorkbenchSet{ID: id, Name: name, Brief: brief, Script: script, APIKeyID: apiKeyID, GenerationSettings: saved, CreatedAt: now, UpdatedAt: now, Shots: []VideoWorkbenchShot{}}, nil
}

func validVideoWorkbenchSetFields(name, brief, script, apiKeyID string) bool {
	return strings.TrimSpace(name) != "" && len([]rune(name)) <= 100 && strings.TrimSpace(brief) != "" && len([]rune(brief)) <= 200 && strings.TrimSpace(script) != "" && len([]rune(script)) <= 50000 && sanitizeArtifactID(apiKeyID)
}

func insertPendingVideoVersion(ctx context.Context, tx *sql.Tx, viewerID, setID, shotID string, input VideoWorkbenchInput, now int64) (VideoWorkbenchGeneration, error) {
	var next int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(attempt_no),0)+1 FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND shot_id=$2`, viewerID, shotID).Scan(&next); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	id, err := newArtifactID()
	if err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+videoWorkbenchGenerationsTable+` (system_account_id,id,set_id,shot_id,attempt_no,request_id,request_hash,request_snapshot_json,status,created_at,updated_at) VALUES($1,$2,$3,$4,$5,'','',$6::jsonb,'pending',$7,$7)`, viewerID, id, setID, shotID, next, string(raw), now); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+videoWorkbenchShotsTable+` SET latest_generation_id=$3,preferred_generation_id=$3,updated_at=$4 WHERE system_account_id=$1 AND id=$2`, viewerID, shotID, id, now); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	return VideoWorkbenchGeneration{ID: id, ViewerID: viewerID, SetID: setID, ShotID: shotID, AttemptNo: next, Input: input, Status: "pending", CreatedAt: now, UpdatedAt: now, TrackingState: "available"}, nil
}

// CreateShot appends a draft shot to a set while serializing sort-index
// allocation against the set row. The caller can then persist a generation
// attempt against the returned shot ID.
func (s *PGVideoWorkbenchStore) CreateShot(ctx context.Context, viewerID, setID string, input VideoWorkbenchInput, titles ...*string) (VideoWorkbenchShot, error) {
	var title string
	if len(titles) > 0 && titles[0] != nil {
		title = strings.TrimSpace(*titles[0])
		if title == "" || len([]rune(title)) > 120 {
			return VideoWorkbenchShot{}, ErrVideoWorkbenchInvalidUpdate
		}
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchShot{}, err
	}
	if !s.available() {
		return VideoWorkbenchShot{}, ErrVideoWorkbenchStoreUnavailable
	}
	if strings.TrimSpace(setID) == "" {
		return VideoWorkbenchShot{}, ErrVideoWorkbenchNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VideoWorkbenchShot{}, err
	}
	defer tx.Rollback()
	var name, brief, script, key string
	var settingsRaw []byte
	if err := tx.QueryRowContext(ctx, `SELECT name,brief,script,api_key_id,generation_settings FROM `+videoWorkbenchSetsTable+` WHERE system_account_id=$1 AND id=$2 FOR UPDATE`, viewerID, setID).Scan(&name, &brief, &script, &key, &settingsRaw); errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchShot{}, ErrVideoWorkbenchNotFound
	} else if err != nil {
		return VideoWorkbenchShot{}, err
	}
	if !validVideoWorkbenchSetFields(name, brief, script, key) {
		return VideoWorkbenchShot{}, ErrVideoWorkbenchSetIncomplete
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
	var next int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sort_index),-1)+1 FROM `+videoWorkbenchShotsTable+` WHERE system_account_id=$1 AND set_id=$2`, viewerID, setID).Scan(&next); err != nil {
		return VideoWorkbenchShot{}, err
	}
	id, err := newArtifactID()
	if err != nil {
		return VideoWorkbenchShot{}, err
	}
	now := time.Now().UnixMilli()
	if _, err = tx.ExecContext(ctx, `INSERT INTO `+videoWorkbenchShotsTable+` (system_account_id,id,set_id,sort_index,title,draft_input,latest_generation_id,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6::jsonb,'',$7,$7)`, viewerID, id, setID, next, title, string(raw), now); err != nil {
		return VideoWorkbenchShot{}, err
	}
	version, err := insertPendingVideoVersion(ctx, tx, viewerID, setID, id, input, now)
	if err != nil {
		return VideoWorkbenchShot{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+videoWorkbenchSetsTable+` SET updated_at=GREATEST(updated_at+1,$3) WHERE system_account_id=$1 AND id=$2`, viewerID, setID, now); err != nil {
		return VideoWorkbenchShot{}, err
	}
	if err = tx.Commit(); err != nil {
		return VideoWorkbenchShot{}, err
	}
	return VideoWorkbenchShot{ID: id, SetID: setID, Title: title, SortIndex: next, Input: input, LatestGenerationID: version.ID, PreferredGenerationID: version.ID, CreatedAt: now, UpdatedAt: now, Generations: []VideoWorkbenchGeneration{version}}, nil
}

// GetShotSetID resolves a shot within the viewer scope. Callers use this
// before reading referenced assets so a shot ID cannot be combined with an
// arbitrary set ID to cross the ownership boundary.
func (s *PGVideoWorkbenchStore) GetShotSetID(ctx context.Context, viewerID, shotID string) (string, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return "", err
	}
	if !s.available() {
		return "", ErrVideoWorkbenchStoreUnavailable
	}
	var setID string
	err := s.db.QueryRowContext(ctx, `SELECT set_id FROM `+videoWorkbenchShotsTable+` WHERE system_account_id=$1 AND id=$2`, viewerID, shotID).Scan(&setID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrVideoWorkbenchNotFound
	}
	return setID, err
}

// CreateAttempt serializes attempts for a shot and atomically persists the
// immutable input snapshot, attempt number, latest-generation pointer, and
// idempotency record before any upstream dispatch.
func (s *PGVideoWorkbenchStore) CreateAttempt(ctx context.Context, viewerID, setID, shotID, requestID, requestHash string, input VideoWorkbenchInput, inputTail decodedImage, expectedSettings ...*VideoWorkbenchGenerationSettings) (VideoWorkbenchGeneration, bool, error) {
	return s.createAttempt(ctx, viewerID, setID, shotID, requestID, requestHash, input, inputTail, "", expectedSettings...)
}

func (s *PGVideoWorkbenchStore) createAttempt(ctx context.Context, viewerID, setID, shotID, requestID, requestHash string, input VideoWorkbenchInput, inputTail decodedImage, pendingVersionID string, expectedSettings ...*VideoWorkbenchGenerationSettings) (VideoWorkbenchGeneration, bool, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	if !s.available() {
		return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchStoreUnavailable
	}
	var existing VideoWorkbenchGeneration
	if requestID == "" || requestHash == "" {
		return VideoWorkbenchGeneration{}, false, errors.New("request id and hash are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, viewerID+":"+requestID); err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	err = tx.QueryRowContext(ctx, `SELECT request_hash,target_set_id,target_shot_id,generation_id,deleted FROM `+videoWorkbenchDedupTable+` WHERE system_account_id=$1 AND request_id=$2 FOR UPDATE`, viewerID, requestID).
		Scan(new(string), new(string), new(string), new(string), new(bool))
	if err == nil {
		var hash, targetSet, targetShot, generationID string
		var deleted bool
		err = tx.QueryRowContext(ctx, `SELECT request_hash,target_set_id,target_shot_id,generation_id,deleted FROM `+videoWorkbenchDedupTable+` WHERE system_account_id=$1 AND request_id=$2`, viewerID, requestID).Scan(&hash, &targetSet, &targetShot, &generationID, &deleted)
		if err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
		if hash != requestHash || (setID != "" && targetSet != setID) || (shotID != "" && targetShot != shotID) {
			return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchIdempotencyConflict
		}
		if deleted {
			return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchTargetDeleted
		}
		existing, err = scanVideoWorkbenchGeneration(tx.QueryRowContext(ctx, `SELECT system_account_id,id,set_id,shot_id,attempt_no,request_id,request_hash,request_snapshot_json,status,media_job_id,error_message,created_at,updated_at,completed_at,last_known_status,tracking_state,tracking_error FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND id=$2`, viewerID, generationID))
		if err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchGeneration{}, false, err
	}
	now := time.Now().UnixMilli()
	if setID == "" {
		return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchSetIncomplete
	}
	var name, brief, script, key string
	var settingsRaw []byte
	if err := tx.QueryRowContext(ctx, `SELECT name,brief,script,api_key_id,generation_settings FROM `+videoWorkbenchSetsTable+` WHERE system_account_id=$1 AND id=$2 FOR UPDATE`, viewerID, setID).Scan(&name, &brief, &script, &key, &settingsRaw); errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchNotFound
	} else if err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	if !validVideoWorkbenchSetFields(name, brief, script, key) {
		return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchSetIncomplete
	}
	if key != input.APIKeyID {
		return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchSetChanged
	}
	settings, err := decodeVideoWorkbenchSettings(settingsRaw)
	if err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	if err := validateVideoWorkbenchSetFormat(settings); err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	if len(expectedSettings) > 0 {
		expected, current := expectedSettings[0], settings
		if (expected == nil) != (current == nil) || (expected != nil && (expected.AspectRatio != current.AspectRatio || expected.Resolution != current.Resolution)) {
			return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchSetChanged
		}
	}
	if settings != nil && (settings.AspectRatio != input.Params.AspectRatio || settings.Resolution != input.Params.Resolution) {
		return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchSetChanged
	}
	model, _ := workbenchModelCapability(input.ModelID)
	sequential := settings != nil && model.SupportsFirstFrame
	if sequential {
		previous, err := previousWorkbenchShot(ctx, tx, viewerID, setID, shotID)
		if err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
		if previous.number > 0 && previous.status != "completed" {
			return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchPreviousIncomplete
		}
		if previous.number > 0 {
			if !usesAutomaticWorkbenchFirstFrame(input, model) {
				return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchContinuityConflict
			}
			if frame := input.Inputs.FirstFrame; frame == nil || frame.SourceGenerationID != previous.generationID {
				return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchPreviousChanged
			}
		}
	}
	var lockedShot string
	if shotID != "" {
		if err := tx.QueryRowContext(ctx, `SELECT id FROM `+videoWorkbenchShotsTable+` WHERE system_account_id=$1 AND set_id=$2 AND id=$3 FOR UPDATE`, viewerID, setID, shotID).Scan(&lockedShot); errors.Is(err, sql.ErrNoRows) {
			return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchNotFound
		} else if err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
	} else {
		shotID, err = newArtifactID()
		if err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO `+videoWorkbenchShotsTable+` (system_account_id,id,set_id,sort_index,draft_input,latest_generation_id,created_at,updated_at) VALUES($1,$2,$3,(SELECT COALESCE(MAX(sort_index),-1)+1 FROM `+videoWorkbenchShotsTable+` WHERE system_account_id=$1 AND set_id=$3),'{}'::jsonb,'',$4,$4)`, viewerID, shotID, setID, now); err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND set_id=$2 AND ($3 OR shot_id=$4) AND status IN ('submitting','submission_unknown','queued','running'))`, viewerID, setID, sequential, shotID).Scan(&active); err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	if active {
		return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchInUse
	}
	if err := lockAndValidateVideoWorkbenchAssets(ctx, tx, viewerID, setID, input); err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	input.AssetSnapshots, err = snapshotVideoWorkbenchAssets(ctx, tx, viewerID, setID, input.Inputs)
	if err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	snapshot, err := json.Marshal(input)
	if err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	var next int
	var id string
	createdAt := now
	if pendingVersionID != "" {
		id = pendingVersionID
		err = tx.QueryRowContext(ctx, `UPDATE `+videoWorkbenchGenerationsTable+` SET request_id=$5,request_hash=$6,request_snapshot_json=$7::jsonb,status='submitting',updated_at=$8,input_tail_mime=$9,input_tail_data=COALESCE($10::bytea,''::bytea) WHERE system_account_id=$1 AND set_id=$2 AND shot_id=$3 AND id=$4 AND status='pending' RETURNING attempt_no,created_at`, viewerID, setID, shotID, id, requestID, requestHash, string(snapshot), now, inputTail.MIME, inputTail.Data).Scan(&next, &createdAt)
		if errors.Is(err, sql.ErrNoRows) {
			return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchTransitionInvalid
		}
		if err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
	} else {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(attempt_no),0)+1 FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND shot_id=$2`, viewerID, shotID).Scan(&next); err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
		id, err = newArtifactID()
		if err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO `+videoWorkbenchGenerationsTable+` (system_account_id,id,set_id,shot_id,attempt_no,request_id,request_hash,request_snapshot_json,status,created_at,updated_at,input_tail_mime,input_tail_data) VALUES($1,$2,$3,$4,$5,$6,$7,$8::jsonb,'submitting',$9,$9,$10,COALESCE($11::bytea,''::bytea))`, viewerID, id, setID, shotID, next, requestID, requestHash, string(snapshot), now, inputTail.MIME, inputTail.Data); err != nil {
			return VideoWorkbenchGeneration{}, false, err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO `+videoWorkbenchDedupTable+` (system_account_id,request_id,request_hash,target_set_id,target_shot_id,generation_id,created_at) VALUES($1,$2,$3,$4,$5,$6,$7)`, viewerID, requestID, requestHash, setID, shotID, id, now); err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+videoWorkbenchShotsTable+` SET latest_generation_id=$4,updated_at=$5 WHERE system_account_id=$1 AND set_id=$2 AND id=$3`, viewerID, setID, shotID, id, now); err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	return VideoWorkbenchGeneration{ID: id, ViewerID: viewerID, SetID: setID, ShotID: shotID, AttemptNo: next, RequestID: requestID, RequestHash: requestHash, Input: input, Status: "submitting", CreatedAt: createdAt, UpdatedAt: now, TrackingState: "available"}, true, nil
}

type workbenchPreviousShot struct {
	number       int
	generationID string
	status       string
}

func (s *PGVideoWorkbenchStore) usesWorkbenchSequence(ctx context.Context, generation VideoWorkbenchGeneration) (bool, error) {
	model, _ := workbenchModelCapability(generation.Input.ModelID)
	if !model.SupportsFirstFrame {
		return false, nil
	}
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT generation_settings FROM `+videoWorkbenchSetsTable+` WHERE system_account_id=$1 AND id=$2`, generation.ViewerID, generation.SetID).Scan(&raw)
	if err != nil {
		return false, err
	}
	settings, err := decodeVideoWorkbenchSettings(raw)
	return settings != nil, err
}

func previousWorkbenchShot(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, viewerID, setID, shotID string) (workbenchPreviousShot, error) {
	var previous workbenchPreviousShot
	err := db.QueryRowContext(ctx, `SELECT previous.sort_index+1, COALESCE(g.id, ''), COALESCE(g.status, '')
		FROM `+videoWorkbenchShotsTable+` previous
		LEFT JOIN `+videoWorkbenchGenerationsTable+` g ON g.system_account_id=previous.system_account_id AND g.shot_id=previous.id
			AND g.id=COALESCE(NULLIF(previous.preferred_generation_id,''), previous.latest_generation_id)
		WHERE previous.system_account_id=$1 AND previous.set_id=$2 AND ($3='' OR (previous.sort_index,previous.id) < (
			SELECT current.sort_index,current.id FROM `+videoWorkbenchShotsTable+` current WHERE current.system_account_id=$1 AND current.set_id=$2 AND current.id=$3))
		ORDER BY previous.sort_index DESC, previous.id DESC LIMIT 1`, viewerID, setID, shotID).
		Scan(&previous.number, &previous.generationID, &previous.status)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return previous, err
}

func snapshotVideoWorkbenchAssets(ctx context.Context, tx *sql.Tx, viewerID, setID string, inputs VideoWorkbenchMedia) ([]VideoWorkbenchAssetSnapshot, error) {
	var result []VideoWorkbenchAssetSnapshot
	appendAssets := func(ids []string, role string) error {
		for _, id := range ids {
			item := VideoWorkbenchAssetSnapshot{ID: id, Role: role}
			err := tx.QueryRowContext(ctx, `SELECT label,description,category,checksum,external_url FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND id=$3`, viewerID, setID, id).Scan(&item.Label, &item.Description, &item.Category, &item.Checksum, &item.URL)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrVideoWorkbenchNotFound
			}
			if err != nil {
				return err
			}
			result = append(result, item)
		}
		return nil
	}
	if err := appendAssets(inputs.ReferenceAssetIDs, "reference_image"); err != nil {
		return nil, err
	}
	if err := appendAssets(inputs.ReferenceAudioAssetIDs, "reference_audio"); err != nil {
		return nil, err
	}
	if err := appendAssets(inputs.ReferenceVideoAssetIDs, "reference_video"); err != nil {
		return nil, err
	}
	if inputs.FirstFrame != nil && inputs.FirstFrame.Source == "asset" {
		if err := appendAssets([]string{inputs.FirstFrame.AssetID}, "first_frame"); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func lockAndValidateVideoWorkbenchAssets(ctx context.Context, tx *sql.Tx, viewerID, setID string, input VideoWorkbenchInput) error {
	for assetID, category := range input.Inputs.assetRoles() {
		var found string
		err := tx.QueryRowContext(ctx, `SELECT id FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND id=$3 AND category=$4 AND NOT archived`, viewerID, setID, assetID, category).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrVideoWorkbenchNotFound
		}
		if err != nil {
			return err
		}
	}
	if firstFrame := input.Inputs.FirstFrame; firstFrame != nil && firstFrame.Source == "generation_last_frame" {
		var found string
		err := tx.QueryRowContext(ctx, `SELECT id FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND set_id=$2 AND id=$3 AND status='completed'`, viewerID, setID, firstFrame.SourceGenerationID).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrVideoWorkbenchNotFound
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *PGVideoWorkbenchStore) LookupAttempt(ctx context.Context, viewerID, requestID, requestHash string) (VideoWorkbenchGeneration, bool, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	if !s.available() {
		return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchStoreUnavailable
	}
	var hash, setID, shotID, generationID string
	var deleted bool
	err := s.db.QueryRowContext(ctx, `SELECT request_hash,target_set_id,target_shot_id,generation_id,deleted FROM `+videoWorkbenchDedupTable+` WHERE system_account_id=$1 AND request_id=$2`, viewerID, requestID).Scan(&hash, &setID, &shotID, &generationID, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchGeneration{}, false, nil
	}
	if err != nil {
		return VideoWorkbenchGeneration{}, false, err
	}
	if hash != requestHash {
		return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchIdempotencyConflict
	}
	if deleted {
		return VideoWorkbenchGeneration{}, false, ErrVideoWorkbenchTargetDeleted
	}
	g, err := s.GetGeneration(ctx, viewerID, generationID)
	return g, err == nil, err
}

func (s *PGVideoWorkbenchStore) setTracking(ctx context.Context, viewer, id, expectedStatus, state, message string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE `+videoWorkbenchGenerationsTable+` SET tracking_state=$4, tracking_error=$5 WHERE system_account_id=$1 AND id=$2 AND status=$3`, viewer, id, expectedStatus, state, message)
	return err
}

func (s *PGVideoWorkbenchStore) UpdateGeneration(ctx context.Context, viewerID, id, expectedStatus, nextStatus, jobID, message string) (VideoWorkbenchGeneration, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if !s.available() {
		return VideoWorkbenchGeneration{}, ErrVideoWorkbenchStoreUnavailable
	}
	if !validVideoWorkbenchTransition(expectedStatus, nextStatus) {
		return VideoWorkbenchGeneration{}, ErrVideoWorkbenchTransitionInvalid
	}
	now := time.Now().UnixMilli()
	completed := int64(0)
	if nextStatus == "completed" || nextStatus == "failed" || nextStatus == "cancelled" || nextStatus == "abandoned" {
		completed = now
	}
	result, err := s.db.ExecContext(ctx, `UPDATE `+videoWorkbenchGenerationsTable+` SET status=$4,media_job_id=CASE WHEN $5<>'' THEN $5 ELSE media_job_id END,error_message=$6,updated_at=$7,completed_at=CASE WHEN $8::bigint>0 THEN $8::bigint ELSE completed_at END,last_known_status=CASE WHEN $4 IN ('queued','running','completed','failed','cancelled') THEN $4 ELSE last_known_status END,tracking_state='available',tracking_error='' WHERE system_account_id=$1 AND id=$2 AND status=$3`, viewerID, id, expectedStatus, nextStatus, jobID, message, now, completed)
	if err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if n == 0 {
		return VideoWorkbenchGeneration{}, ErrVideoWorkbenchTransitionInvalid
	}
	return s.GetGeneration(ctx, viewerID, id)
}

// RecoverStaleSubmissions marks attempts left in submitting by a crashed
// gateway as submission_unknown. It never redispatches them because the
// upstream may already have accepted and billed the original request.
func (s *PGVideoWorkbenchStore) RecoverStaleSubmissions(ctx context.Context, before int64) (int64, error) {
	if !s.available() {
		return 0, ErrVideoWorkbenchStoreUnavailable
	}
	if before <= 0 {
		return 0, errors.New("recovery cutoff must be positive")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE `+videoWorkbenchGenerationsTable+` SET status='submission_unknown',error_message='网关重启后无法确认上游是否接单',updated_at=$1,tracking_state='available' WHERE status='submitting' AND updated_at<$2`, time.Now().UnixMilli(), before)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func validVideoWorkbenchTransition(from, to string) bool {
	switch from {
	case "submitting":
		return to == "queued" || to == "submission_unknown" || to == "failed" || to == "abandoned"
	case "submission_unknown":
		return to == "abandoned" || to == "queued"
	case "queued":
		return to == "running" || to == "completed" || to == "failed" || to == "cancelled" || to == "abandoned"
	case "running":
		return to == "completed" || to == "failed" || to == "cancelled" || to == "abandoned"
	}
	return false
}

func (s *PGVideoWorkbenchStore) GetGeneration(ctx context.Context, viewerID, id string) (VideoWorkbenchGeneration, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if !s.available() {
		return VideoWorkbenchGeneration{}, ErrVideoWorkbenchStoreUnavailable
	}
	g, err := scanVideoWorkbenchGeneration(s.db.QueryRowContext(ctx, `SELECT system_account_id,id,set_id,shot_id,attempt_no,request_id,request_hash,request_snapshot_json,status,media_job_id,error_message,created_at,updated_at,completed_at,last_known_status,tracking_state,tracking_error FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND id=$2 AND status<>'deleted'`, viewerID, id))
	return g, err
}

func scanVideoWorkbenchGeneration(row *sql.Row) (VideoWorkbenchGeneration, error) {
	var g VideoWorkbenchGeneration
	var raw []byte
	err := row.Scan(&g.ViewerID, &g.ID, &g.SetID, &g.ShotID, &g.AttemptNo, &g.RequestID, &g.RequestHash, &raw, &g.Status, &g.MediaJobID, &g.ErrorMessage, &g.CreatedAt, &g.UpdatedAt, &g.CompletedAt, &g.LastKnownStatus, &g.TrackingState, &g.TrackingError)
	if errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchGeneration{}, ErrVideoWorkbenchNotFound
	}
	if err != nil {
		return VideoWorkbenchGeneration{}, err
	}
	if err = json.Unmarshal(raw, &g.Input); err != nil {
		return VideoWorkbenchGeneration{}, fmt.Errorf("decode video workbench snapshot: %w", err)
	}
	return g, nil
}

func (s *PGVideoWorkbenchStore) ListSets(ctx context.Context, viewerID string) ([]VideoWorkbenchSet, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return nil, err
	}
	if !s.available() {
		return nil, ErrVideoWorkbenchStoreUnavailable
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,brief,script,api_key_id,created_at,updated_at,(SELECT count(*) FROM `+videoWorkbenchShotsTable+` sh WHERE sh.system_account_id=st.system_account_id AND sh.set_id=st.id) FROM `+videoWorkbenchSetsTable+` st WHERE st.system_account_id=$1 ORDER BY updated_at DESC,id DESC`, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VideoWorkbenchSet{}
	for rows.Next() {
		var v VideoWorkbenchSet
		if err := rows.Scan(&v.ID, &v.Name, &v.Brief, &v.Script, &v.APIKeyID, &v.CreatedAt, &v.UpdatedAt, &v.ShotCount); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *PGVideoWorkbenchStore) GetSet(ctx context.Context, viewerID, setID string) (VideoWorkbenchSet, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchSet{}, err
	}
	if !s.available() {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchStoreUnavailable
	}
	var v VideoWorkbenchSet
	var settings []byte
	err := s.db.QueryRowContext(ctx, `SELECT id,name,brief,script,api_key_id,generation_settings,created_at,updated_at FROM `+videoWorkbenchSetsTable+` WHERE system_account_id=$1 AND id=$2`, viewerID, setID).Scan(&v.ID, &v.Name, &v.Brief, &v.Script, &v.APIKeyID, &settings, &v.CreatedAt, &v.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchSet{}, ErrVideoWorkbenchNotFound
	}
	if err != nil {
		return VideoWorkbenchSet{}, err
	}
	if len(settings) > 0 {
		v.GenerationSettings = &VideoWorkbenchGenerationSettings{}
		if err := json.Unmarshal(settings, v.GenerationSettings); err != nil {
			return VideoWorkbenchSet{}, err
		}
	}
	shots, err := s.db.QueryContext(ctx, `SELECT id,set_id,sort_index,title,script_excerpt,draft_input,latest_generation_id,preferred_generation_id,created_at,updated_at FROM `+videoWorkbenchShotsTable+` WHERE system_account_id=$1 AND set_id=$2 ORDER BY sort_index,id`, viewerID, setID)
	if err != nil {
		return VideoWorkbenchSet{}, err
	}
	defer shots.Close()
	for shots.Next() {
		var sh VideoWorkbenchShot
		var raw []byte
		if err := shots.Scan(&sh.ID, &sh.SetID, &sh.SortIndex, &sh.Title, &sh.ScriptExcerpt, &raw, &sh.LatestGenerationID, &sh.PreferredGenerationID, &sh.CreatedAt, &sh.UpdatedAt); err != nil {
			return VideoWorkbenchSet{}, err
		}
		if err := json.Unmarshal(raw, &sh.Input); err != nil {
			return VideoWorkbenchSet{}, err
		}
		v.Shots = append(v.Shots, sh)
	}
	if err := shots.Err(); err != nil {
		return VideoWorkbenchSet{}, err
	}
	if err := shots.Close(); err != nil {
		return VideoWorkbenchSet{}, err
	}
	for i := range v.Shots {
		v.Shots[i].Generations, err = s.listShotGenerations(ctx, viewerID, v.Shots[i].ID)
		if err != nil {
			return VideoWorkbenchSet{}, err
		}
	}
	v.ShotCount = len(v.Shots)
	return v, nil
}

func (s *PGVideoWorkbenchStore) listShotGenerations(ctx context.Context, viewerID, shotID string) ([]VideoWorkbenchGeneration, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT system_account_id,id,set_id,shot_id,attempt_no,request_id,request_hash,request_snapshot_json,status,media_job_id,error_message,created_at,updated_at,completed_at,last_known_status,tracking_state,tracking_error FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND shot_id=$2 AND status<>'deleted' ORDER BY attempt_no DESC`, viewerID, shotID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VideoWorkbenchGeneration{}
	for rows.Next() {
		var g VideoWorkbenchGeneration
		var raw []byte
		if err := rows.Scan(&g.ViewerID, &g.ID, &g.SetID, &g.ShotID, &g.AttemptNo, &g.RequestID, &g.RequestHash, &raw, &g.Status, &g.MediaJobID, &g.ErrorMessage, &g.CreatedAt, &g.UpdatedAt, &g.CompletedAt, &g.LastKnownStatus, &g.TrackingState, &g.TrackingError); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &g.Input); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
