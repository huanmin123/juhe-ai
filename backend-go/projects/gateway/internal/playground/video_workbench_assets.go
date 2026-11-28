package playground

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaymedia"
	"github.com/huanminabc/juhe-ai/backend-go-platform/mediaduration"
)

const videoWorkbenchAssetMaxBytes = 10 * 1024 * 1024
const videoWorkbenchAudioMaxBytes = 8 * 1024 * 1024

var errVideoWorkbenchAssetNotFound = errors.New("video workbench asset not found")

type videoWorkbenchAssetInputError struct{ message string }

func (e *videoWorkbenchAssetInputError) Error() string { return e.message }

type videoWorkbenchAssetInUseError struct{ shots []string }

func (e *videoWorkbenchAssetInUseError) Error() string {
	return "素材被以下分镜引用，无法删除：" + strings.Join(e.shots, "、")
}

type VideoWorkbenchAsset struct {
	ID          string `json:"id"`
	SetID       string `json:"setId"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Category    string `json:"category"`
	MimeType    string `json:"mimeType"`
	DurationMS  int64  `json:"durationMs"`
	ByteSize    int64  `json:"byteSize"`
	Checksum    string `json:"checksum"`
	CreatedAt   int64  `json:"createdAt"`
	ContentURL  string `json:"contentUrl"`
}

type VideoWorkbenchAssetStore interface {
	UploadVideoWorkbenchAsset(context.Context, string, string, string, string, string, string, []byte) (VideoWorkbenchAsset, error)
	CreateVideoWorkbenchAssetFromURL(context.Context, string, string, string, string, string) (VideoWorkbenchAsset, error)
	UpdateVideoWorkbenchAsset(context.Context, string, string, string, string, string) (VideoWorkbenchAsset, error)
	ListVideoWorkbenchAssets(context.Context, string, string) ([]VideoWorkbenchAsset, error)
	OpenVideoWorkbenchAsset(context.Context, string, string, string) (*videoWorkbenchAssetContent, error)
	DeleteVideoWorkbenchAsset(context.Context, string, string, string) error
	ReadVideoWorkbenchImages(context.Context, string, string, []string) (map[string]decodedImage, error)
	ReadVideoWorkbenchAudio(context.Context, string, string, []string) (map[string]videoWorkbenchAudio, error)
	ReadVideoWorkbenchAssetReferences(context.Context, string, string, []string) (map[string]videoWorkbenchAssetReference, error)
}

type videoWorkbenchAudio struct {
	Data       []byte
	MIME       string
	DurationMS int64
}

func inspectVideoWorkbenchAsset(data []byte, declaredType string) (category, mimeType string, durationMS int64, err error) {
	if len(data) == 0 || len(data) > videoWorkbenchAssetMaxBytes {
		return "", "", 0, &videoWorkbenchAssetInputError{"素材必须大于 0 且不超过 10 MiB"}
	}
	if mimeType = sniffImageMIME(data); mimeType != "" {
		category = "image"
	} else if parsed, ok := mediaduration.Parse(data, mediaduration.Options{}); ok && (parsed.Format == mediaduration.FormatWAV || parsed.Format == mediaduration.FormatMP3) {
		if len(data) > videoWorkbenchAudioMaxBytes {
			return "", "", 0, &videoWorkbenchAssetInputError{"音频不能超过 8 MiB"}
		}
		category = "audio"
		mimeType = "audio/wav"
		if parsed.Format == mediaduration.FormatMP3 {
			mimeType = "audio/mpeg"
		}
		durationMS = int64(math.Ceil(parsed.Seconds * 1000))
	} else {
		return "", "", 0, &videoWorkbenchAssetInputError{"素材必须是 PNG、JPEG、WebP 图片或有效的 WAV、MP3 音频"}
	}
	if declaredType != "" && declaredType != "application/octet-stream" && declaredType != mimeType && !(mimeType == "audio/wav" && (declaredType == "audio/x-wav" || declaredType == "audio/wave")) && !(mimeType == "audio/mpeg" && declaredType == "audio/mp3") {
		return "", "", 0, &videoWorkbenchAssetInputError{"文件类型与素材内容不一致"}
	}
	return category, mimeType, durationMS, nil
}

type videoWorkbenchAssetContent struct {
	Data     []byte
	MimeType string
	Filename string
}

type pgVideoWorkbenchAssetStore struct{ db *sql.DB }

func NewPGVideoWorkbenchAssetStore(db *sql.DB) VideoWorkbenchAssetStore {
	return &pgVideoWorkbenchAssetStore{db: db}
}

func validateVideoWorkbenchAssetMetadata(label, description string) (string, string, error) {
	label, description = strings.TrimSpace(label), strings.TrimSpace(description)
	if label == "" || strings.ContainsAny(label, "\r\n") || len([]rune(label)) > 200 {
		return "", "", &videoWorkbenchAssetInputError{"请填写素材名称（最多 200 字，不能换行）"}
	}
	if description == "" || len([]rune(description)) > 4000 {
		return "", "", &videoWorkbenchAssetInputError{"请填写素材描述（最多 4000 字）"}
	}
	return label, description, nil
}

func (s *pgVideoWorkbenchAssetStore) UploadVideoWorkbenchAsset(ctx context.Context, viewerID, setID, label, description, filename, declaredType string, data []byte) (VideoWorkbenchAsset, error) {
	if s == nil || s.db == nil {
		return VideoWorkbenchAsset{}, errArtifactStoreUnavailable
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchAsset{}, err
	}
	if !sanitizeArtifactID(setID) {
		return VideoWorkbenchAsset{}, errVideoWorkbenchAssetNotFound
	}
	category, mimeType, durationMS, err := inspectVideoWorkbenchAsset(data, declaredType)
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	label, description, err = validateVideoWorkbenchAssetMetadata(label, description)
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	id, err := newArtifactID()
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	now := time.Now().UnixMilli()
	checksum := sha256.Sum256(data)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	defer tx.Rollback()
	var lockedSet string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM juhe_business.playground_video_sets WHERE system_account_id=$1 AND id=$2 FOR UPDATE`, viewerID, setID).Scan(&lockedSet); errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchAsset{}, errVideoWorkbenchAssetNotFound
	} else if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO juhe_business.playground_video_assets (system_account_id,id,set_id,category,label,description,mime_type,data,byte_size,checksum,duration_ms,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, viewerID, id, setID, category, label, description, mimeType, data, len(data), hex.EncodeToString(checksum[:]), durationMS, now)
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE juhe_business.playground_video_sets SET updated_at=GREATEST(updated_at+1,$3) WHERE system_account_id=$1 AND id=$2`, viewerID, setID, now); err != nil {
		return VideoWorkbenchAsset{}, err
	}
	if err := tx.Commit(); err != nil {
		return VideoWorkbenchAsset{}, err
	}
	return VideoWorkbenchAsset{ID: id, SetID: setID, Label: label, Description: description, Category: category, MimeType: mimeType, DurationMS: durationMS, ByteSize: int64(len(data)), Checksum: hex.EncodeToString(checksum[:]), CreatedAt: now, ContentURL: videoWorkbenchAssetURL(setID, id)}, nil
}

func (s *pgVideoWorkbenchAssetStore) CreateVideoWorkbenchAssetFromURL(ctx context.Context, viewerID, setID, label, description, rawURL string) (VideoWorkbenchAsset, error) {
	if s == nil || s.db == nil {
		return VideoWorkbenchAsset{}, errArtifactStoreUnavailable
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchAsset{}, err
	}
	if !sanitizeArtifactID(setID) {
		return VideoWorkbenchAsset{}, errVideoWorkbenchAssetNotFound
	}
	externalURL := strings.TrimSpace(rawURL)
	if externalURL == "" || len(externalURL) > 2048 {
		return VideoWorkbenchAsset{}, &videoWorkbenchAssetInputError{"请填写参考视频的公网 URL（最多 2048 字符）"}
	}
	if err := gatewaymedia.ValidateArtifactURL(externalURL); err != nil {
		return VideoWorkbenchAsset{}, &videoWorkbenchAssetInputError{"参考视频必须是公网 http(s) URL"}
	}
	label, description, err := validateVideoWorkbenchAssetMetadata(label, description)
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	id, err := newArtifactID()
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	now := time.Now().UnixMilli()
	checksum := sha256.Sum256([]byte(externalURL))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	defer tx.Rollback()
	var lockedSet string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM juhe_business.playground_video_sets WHERE system_account_id=$1 AND id=$2 FOR UPDATE`, viewerID, setID).Scan(&lockedSet); errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchAsset{}, errVideoWorkbenchAssetNotFound
	} else if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	var existing string
	err = tx.QueryRowContext(ctx, `SELECT id FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND category='video' AND external_url=$3 AND NOT archived`, viewerID, setID, externalURL).Scan(&existing)
	switch {
	case err == nil:
		return VideoWorkbenchAsset{}, &videoWorkbenchAssetInputError{"该参考视频地址已在集内素材中"}
	case !errors.Is(err, sql.ErrNoRows):
		return VideoWorkbenchAsset{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO juhe_business.playground_video_assets (system_account_id,id,set_id,category,label,description,mime_type,data,byte_size,checksum,duration_ms,external_url,created_at) VALUES ($1,$2,$3,'video',$4,$5,'',''::bytea,0,$6,0,$7,$8)`, viewerID, id, setID, label, description, hex.EncodeToString(checksum[:]), externalURL, now); err != nil {
		return VideoWorkbenchAsset{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE juhe_business.playground_video_sets SET updated_at=GREATEST(updated_at+1,$3) WHERE system_account_id=$1 AND id=$2`, viewerID, setID, now); err != nil {
		return VideoWorkbenchAsset{}, err
	}
	if err := tx.Commit(); err != nil {
		return VideoWorkbenchAsset{}, err
	}
	return VideoWorkbenchAsset{ID: id, SetID: setID, Label: label, Description: description, Category: "video", Checksum: hex.EncodeToString(checksum[:]), CreatedAt: now, ContentURL: externalURL}, nil
}

func (s *pgVideoWorkbenchAssetStore) ListVideoWorkbenchAssets(ctx context.Context, viewerID, setID string) ([]VideoWorkbenchAsset, error) {
	if s == nil || s.db == nil {
		return nil, errArtifactStoreUnavailable
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return nil, err
	}
	if !sanitizeArtifactID(setID) {
		return nil, errVideoWorkbenchAssetNotFound
	}
	if err := s.requireSet(ctx, viewerID, setID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,set_id,label,description,category,mime_type,duration_ms,byte_size,checksum,created_at,external_url FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND NOT archived ORDER BY created_at,id`, viewerID, setID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	assets := []VideoWorkbenchAsset{}
	for rows.Next() {
		var a VideoWorkbenchAsset
		var externalURL string
		if err := rows.Scan(&a.ID, &a.SetID, &a.Label, &a.Description, &a.Category, &a.MimeType, &a.DurationMS, &a.ByteSize, &a.Checksum, &a.CreatedAt, &externalURL); err != nil {
			return nil, err
		}
		if a.Category == "video" {
			a.ContentURL = externalURL
		} else {
			a.ContentURL = videoWorkbenchAssetURL(setID, a.ID)
		}
		assets = append(assets, a)
	}
	return assets, rows.Err()
}

func (s *pgVideoWorkbenchAssetStore) UpdateVideoWorkbenchAsset(ctx context.Context, viewerID, setID, assetID, label, description string) (VideoWorkbenchAsset, error) {
	if s == nil || s.db == nil {
		return VideoWorkbenchAsset{}, errArtifactStoreUnavailable
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchAsset{}, err
	}
	if !sanitizeArtifactID(setID) || !sanitizeArtifactID(assetID) {
		return VideoWorkbenchAsset{}, errVideoWorkbenchAssetNotFound
	}
	label, description, err := validateVideoWorkbenchAssetMetadata(label, description)
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	defer tx.Rollback()
	var locked string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM juhe_business.playground_video_sets WHERE system_account_id=$1 AND id=$2 FOR UPDATE`, viewerID, setID).Scan(&locked); errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchAsset{}, errVideoWorkbenchAssetNotFound
	} else if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	var a VideoWorkbenchAsset
	var externalURL string
	err = tx.QueryRowContext(ctx, `UPDATE juhe_business.playground_video_assets SET label=$4,description=$5 WHERE system_account_id=$1 AND set_id=$2 AND id=$3 AND NOT archived RETURNING id,set_id,label,description,category,mime_type,duration_ms,byte_size,checksum,created_at,external_url`, viewerID, setID, assetID, label, description).Scan(&a.ID, &a.SetID, &a.Label, &a.Description, &a.Category, &a.MimeType, &a.DurationMS, &a.ByteSize, &a.Checksum, &a.CreatedAt, &externalURL)
	if errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchAsset{}, errVideoWorkbenchAssetNotFound
	}
	if err != nil {
		return VideoWorkbenchAsset{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE juhe_business.playground_video_sets SET updated_at=GREATEST(updated_at+1,$3) WHERE system_account_id=$1 AND id=$2`, viewerID, setID, time.Now().UnixMilli()); err != nil {
		return VideoWorkbenchAsset{}, err
	}
	if err = tx.Commit(); err != nil {
		return VideoWorkbenchAsset{}, err
	}
	if a.Category == "video" {
		a.ContentURL = externalURL
	} else {
		a.ContentURL = videoWorkbenchAssetURL(setID, assetID)
	}
	return a, nil
}

func (s *pgVideoWorkbenchAssetStore) OpenVideoWorkbenchAsset(ctx context.Context, viewerID, setID, assetID string) (*videoWorkbenchAssetContent, error) {
	if s == nil || s.db == nil {
		return nil, errArtifactStoreUnavailable
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return nil, err
	}
	if !sanitizeArtifactID(setID) || !sanitizeArtifactID(assetID) {
		return nil, errVideoWorkbenchAssetNotFound
	}
	var c videoWorkbenchAssetContent
	var externalURL string
	err := s.db.QueryRowContext(ctx, `SELECT data,mime_type,label,external_url FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND id=$3 AND NOT archived`, viewerID, setID, assetID).Scan(&c.Data, &c.MimeType, &c.Filename, &externalURL)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errVideoWorkbenchAssetNotFound
	}
	if err != nil {
		return nil, err
	}
	if externalURL != "" {
		return nil, &videoWorkbenchAssetInputError{"参考视频为公网 URL 素材，不提供本地内容下载"}
	}
	return &c, nil
}

func (s *pgVideoWorkbenchAssetStore) DeleteVideoWorkbenchAsset(ctx context.Context, viewerID, setID, assetID string) error {
	if s == nil || s.db == nil {
		return errArtifactStoreUnavailable
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return err
	}
	if !sanitizeArtifactID(setID) || !sanitizeArtifactID(assetID) {
		return errVideoWorkbenchAssetNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM juhe_business.playground_video_sets WHERE system_account_id=$1 AND id=$2 FOR UPDATE`, viewerID, setID).Scan(&locked); errors.Is(err, sql.ErrNoRows) {
		return errVideoWorkbenchAssetNotFound
	} else if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT s.sort_index,s.title,s.draft_input,g.request_snapshot_json,g.attempt_no FROM juhe_business.playground_video_shots s LEFT JOIN juhe_business.playground_video_generations g ON g.system_account_id=s.system_account_id AND g.set_id=s.set_id AND g.shot_id=s.id WHERE s.system_account_id=$1 AND s.set_id=$2 ORDER BY s.sort_index,g.attempt_no`, viewerID, setID)
	if err != nil {
		return err
	}
	shots, err := videoWorkbenchAssetReferences(rows, assetID)
	if err != nil {
		return err
	}
	if len(shots) > 0 {
		return &videoWorkbenchAssetInUseError{shots: shots}
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND id=$3 AND NOT archived`, viewerID, setID, assetID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errVideoWorkbenchAssetNotFound
	}
	if _, err = tx.ExecContext(ctx, `UPDATE juhe_business.playground_video_sets SET updated_at=GREATEST(updated_at+1,$3) WHERE system_account_id=$1 AND id=$2`, viewerID, setID, time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *pgVideoWorkbenchAssetStore) ReadVideoWorkbenchImages(ctx context.Context, viewerID, setID string, ids []string) (map[string]decodedImage, error) {
	if s == nil || s.db == nil {
		return nil, errArtifactStoreUnavailable
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return nil, err
	}
	if !sanitizeArtifactID(setID) {
		return nil, errVideoWorkbenchAssetNotFound
	}
	result := make(map[string]decodedImage, len(ids))
	totalBytes := 0
	for _, id := range ids {
		if _, ok := result[id]; ok {
			continue
		}
		if !sanitizeArtifactID(id) {
			return nil, errVideoWorkbenchAssetNotFound
		}
		var image decodedImage
		err := s.db.QueryRowContext(ctx, `SELECT data,mime_type FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND id=$3 AND category='image' AND NOT archived`, viewerID, setID, id).Scan(&image.Data, &image.MIME)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errVideoWorkbenchAssetNotFound
		}
		if err != nil {
			return nil, err
		}
		totalBytes += len(image.Data)
		if totalBytes > 10*1024*1024 {
			return nil, &videoWorkbenchAssetInputError{"本次生成引用的素材总大小不能超过 10 MiB"}
		}
		result[id] = image
	}
	return result, nil
}

func (s *pgVideoWorkbenchAssetStore) ReadVideoWorkbenchAudio(ctx context.Context, viewerID, setID string, ids []string) (map[string]videoWorkbenchAudio, error) {
	if s == nil || s.db == nil {
		return nil, errArtifactStoreUnavailable
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return nil, err
	}
	if !sanitizeArtifactID(setID) {
		return nil, errVideoWorkbenchAssetNotFound
	}
	result := make(map[string]videoWorkbenchAudio, len(ids))
	totalBytes := 0
	for _, id := range ids {
		if _, ok := result[id]; ok {
			continue
		}
		if !sanitizeArtifactID(id) {
			return nil, errVideoWorkbenchAssetNotFound
		}
		var audio videoWorkbenchAudio
		err := s.db.QueryRowContext(ctx, `SELECT data,mime_type,duration_ms FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND id=$3 AND category='audio' AND NOT archived`, viewerID, setID, id).Scan(&audio.Data, &audio.MIME, &audio.DurationMS)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errVideoWorkbenchAssetNotFound
		}
		if err != nil {
			return nil, err
		}
		totalBytes += len(audio.Data)
		if totalBytes > videoWorkbenchAudioMaxBytes {
			return nil, &videoWorkbenchAssetInputError{"本次生成引用的音频总大小不能超过 8 MiB"}
		}
		result[id] = audio
	}
	return result, nil
}

// ReadVideoWorkbenchAssetReferences resolves the persisted category (and the
// public URL for video assets) of each prompt-bound asset. The compiler needs
// both to choose the token family and to emit the typed provider part.
func (s *pgVideoWorkbenchAssetStore) ReadVideoWorkbenchAssetReferences(ctx context.Context, viewerID, setID string, ids []string) (map[string]videoWorkbenchAssetReference, error) {
	if s == nil || s.db == nil {
		return nil, errArtifactStoreUnavailable
	}
	if err := validateArtifactViewer(viewerID); err != nil {
		return nil, err
	}
	if !sanitizeArtifactID(setID) {
		return nil, errVideoWorkbenchAssetNotFound
	}
	result := make(map[string]videoWorkbenchAssetReference, len(ids))
	for _, id := range ids {
		if _, ok := result[id]; ok {
			continue
		}
		if !sanitizeArtifactID(id) {
			return nil, errVideoWorkbenchAssetNotFound
		}
		var reference videoWorkbenchAssetReference
		err := s.db.QueryRowContext(ctx, `SELECT category,external_url FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND id=$3 AND NOT archived`, viewerID, setID, id).Scan(&reference.Category, &reference.URL)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errVideoWorkbenchAssetNotFound
		}
		if err != nil {
			return nil, err
		}
		result[id] = reference
	}
	return result, nil
}

func (s *pgVideoWorkbenchAssetStore) requireSet(ctx context.Context, viewerID, setID string) error {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM juhe_business.playground_video_sets WHERE system_account_id=$1 AND id=$2`, viewerID, setID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errVideoWorkbenchAssetNotFound
	}
	return err
}

func videoWorkbenchAssetReferences(rows *sql.Rows, assetID string) ([]string, error) {
	defer rows.Close()
	type reference struct {
		name     string
		draft    bool
		versions []string
	}
	var refs []*reference
	byIndex := map[int]*reference{}
	for rows.Next() {
		var index int
		var title string
		var draft, generation []byte
		var version sql.NullInt64
		if err := rows.Scan(&index, &title, &draft, &generation, &version); err != nil {
			return nil, err
		}
		ref := byIndex[index]
		if ref == nil {
			name := fmt.Sprintf("镜头 %d", index+1)
			if strings.TrimSpace(title) != "" {
				name += " " + strings.TrimSpace(title)
			}
			ref = &reference{name: name}
			byIndex[index] = ref
			refs = append(refs, ref)
		}
		for i, raw := range [][]byte{draft, generation} {
			if len(raw) == 0 {
				continue
			}
			var input VideoWorkbenchInput
			if err := json.Unmarshal(raw, &input); err != nil {
				return nil, err
			}
			if videoWorkbenchInputReferencesAsset(input, assetID) {
				if i == 0 {
					ref.draft = true
				} else if version.Valid {
					ref.versions = append(ref.versions, fmt.Sprintf("V%d", version.Int64))
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var shots []string
	for _, ref := range refs {
		var uses []string
		if ref.draft {
			uses = append(uses, "草稿")
		}
		uses = append(uses, ref.versions...)
		if len(uses) > 0 {
			shots = append(shots, ref.name+"（"+strings.Join(uses, "、")+"）")
		}
	}
	return shots, nil
}

func videoWorkbenchInputReferencesAsset(input VideoWorkbenchInput, assetID string) bool {
	for _, asset := range input.AssetSnapshots {
		if asset.ID == assetID {
			return true
		}
	}
	for _, part := range input.PromptParts {
		if part.AssetID == assetID {
			return true
		}
	}
	for _, ids := range [][]string{input.Inputs.ReferenceAssetIDs, input.Inputs.ReferenceAudioAssetIDs, input.Inputs.ReferenceVideoAssetIDs} {
		for _, id := range ids {
			if id == assetID {
				return true
			}
		}
	}
	return input.Inputs.FirstFrame != nil && input.Inputs.FirstFrame.AssetID == assetID
}

func videoWorkbenchAssetURL(setID, assetID string) string {
	return "/playground/videos/sets/" + setID + "/assets/" + assetID + "/content"
}

func videoWorkbenchAssetDisposition(disposition, filename string) string {
	formatted := mime.FormatMediaType(disposition, map[string]string{"filename": filepath.Base(filename)})
	if formatted == "" {
		return disposition
	}
	return formatted
}

func (rt *playgroundRoutes) videoWorkbenchAssetsUpload(w http.ResponseWriter, r *http.Request) {
	scope, err := rt.deps.ScopeResolver(r)
	if err != nil {
		writeHTTPError(w, unauthorizedError(err))
		return
	}
	if rt.deps.VideoAssets == nil {
		writeHTTPError(w, &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "视频素材存储暂不可用"})
		return
	}
	setID := r.PathValue("setId")
	r.Body = http.MaxBytesReader(w, r.Body, videoWorkbenchAssetMaxBytes+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeHTTPError(w, invalidRequest("上传请求无效或超过大小限制"))
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeHTTPError(w, invalidRequest("请选择图片或 WAV、MP3 音频文件"))
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, videoWorkbenchAssetMaxBytes+1))
	if err != nil || len(data) > videoWorkbenchAssetMaxBytes {
		writeHTTPError(w, invalidRequest("图片不能超过 10 MiB，音频不能超过 8 MiB"))
		return
	}
	declared, _, _ := mime.ParseMediaType(header.Header.Get("Content-Type"))
	asset, err := rt.deps.VideoAssets.UploadVideoWorkbenchAsset(r.Context(), scope.ViewerID, setID, r.FormValue("label"), r.FormValue("description"), filepath.Base(header.Filename), declared, data)
	if err != nil {
		writeHTTPError(w, videoWorkbenchAssetError(err))
		return
	}
	writeOKPayload(w, asset)
}

func (rt *playgroundRoutes) videoWorkbenchAssetsVideoCreate(w http.ResponseWriter, r *http.Request) {
	scope, err := rt.deps.ScopeResolver(r)
	if err != nil {
		writeHTTPError(w, unauthorizedError(err))
		return
	}
	if rt.deps.VideoAssets == nil {
		writeHTTPError(w, &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "视频素材存储暂不可用"})
		return
	}
	body, err := readJSONBody(r, 16<<10)
	var req struct {
		Label       string `json:"label"`
		Description string `json:"description"`
		URL         string `json:"url"`
	}
	if err != nil || decodeWorkbenchManagementRequest(body, &req) != nil {
		writeHTTPError(w, invalidRequest("视频素材请求无效"))
		return
	}
	asset, err := rt.deps.VideoAssets.CreateVideoWorkbenchAssetFromURL(r.Context(), scope.ViewerID, r.PathValue("setId"), req.Label, req.Description, req.URL)
	if err != nil {
		writeHTTPError(w, videoWorkbenchAssetError(err))
		return
	}
	writeOKPayload(w, asset)
}

func (rt *playgroundRoutes) videoWorkbenchAssetsUpdate(w http.ResponseWriter, r *http.Request) {
	scope, err := rt.deps.ScopeResolver(r)
	if err != nil {
		writeHTTPError(w, unauthorizedError(err))
		return
	}
	if rt.deps.VideoAssets == nil {
		writeHTTPError(w, &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "视频素材存储暂不可用"})
		return
	}
	body, err := readJSONBody(r, 32<<10)
	var req struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	}
	if err != nil || decodeWorkbenchManagementRequest(body, &req) != nil {
		writeHTTPError(w, invalidRequest("素材更新请求无效"))
		return
	}
	asset, err := rt.deps.VideoAssets.UpdateVideoWorkbenchAsset(r.Context(), scope.ViewerID, r.PathValue("setId"), r.PathValue("assetId"), req.Label, req.Description)
	if err != nil {
		writeHTTPError(w, videoWorkbenchAssetError(err))
		return
	}
	writeOKPayload(w, asset)
}

func (rt *playgroundRoutes) videoWorkbenchAssetsList(w http.ResponseWriter, r *http.Request) {
	scope, err := rt.deps.ScopeResolver(r)
	if err != nil {
		writeHTTPError(w, unauthorizedError(err))
		return
	}
	if rt.deps.VideoAssets == nil {
		writeHTTPError(w, &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "视频素材存储暂不可用"})
		return
	}
	assets, err := rt.deps.VideoAssets.ListVideoWorkbenchAssets(r.Context(), scope.ViewerID, r.PathValue("setId"))
	if err != nil {
		writeHTTPError(w, videoWorkbenchAssetError(err))
		return
	}
	writeOKPayload(w, map[string]any{"assets": assets})
}

func (rt *playgroundRoutes) videoWorkbenchAssetsContent(w http.ResponseWriter, r *http.Request) {
	scope, err := rt.deps.ScopeResolver(r)
	if err != nil {
		writeHTTPError(w, unauthorizedError(err))
		return
	}
	if rt.deps.VideoAssets == nil {
		http.NotFound(w, r)
		return
	}
	content, err := rt.deps.VideoAssets.OpenVideoWorkbenchAsset(r.Context(), scope.ViewerID, r.PathValue("setId"), r.PathValue("assetId"))
	if err != nil {
		writeHTTPError(w, videoWorkbenchAssetError(err))
		return
	}
	w.Header().Set("Content-Type", content.MimeType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	disp := "inline"
	if r.URL.Query().Get("download") == "1" {
		disp = "attachment"
	}
	w.Header().Set("Content-Disposition", videoWorkbenchAssetDisposition(disp, content.Filename))
	http.ServeContent(w, r, content.Filename, time.Time{}, bytes.NewReader(content.Data))
}

func (rt *playgroundRoutes) videoWorkbenchAssetsDelete(w http.ResponseWriter, r *http.Request) {
	scope, err := rt.deps.ScopeResolver(r)
	if err != nil {
		writeHTTPError(w, unauthorizedError(err))
		return
	}
	if rt.deps.VideoAssets == nil {
		writeHTTPError(w, &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "视频素材存储暂不可用"})
		return
	}
	err = rt.deps.VideoAssets.DeleteVideoWorkbenchAsset(r.Context(), scope.ViewerID, r.PathValue("setId"), r.PathValue("assetId"))
	if err != nil {
		writeHTTPError(w, videoWorkbenchAssetError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func videoWorkbenchAssetError(err error) *HTTPError {
	var inputErr *videoWorkbenchAssetInputError
	var inUseErr *videoWorkbenchAssetInUseError
	switch {
	case errors.Is(err, errVideoWorkbenchAssetNotFound):
		return &HTTPError{Status: 404, Code: "playground_asset_not_found", Message: "素材不存在"}
	case errors.As(err, &inputErr):
		return invalidRequest(inputErr.Error())
	case errors.As(err, &inUseErr):
		return &HTTPError{Status: 409, Code: "playground_asset_in_use", Message: err.Error()}
	case errors.Is(err, errArtifactStoreUnavailable):
		return &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "视频素材存储暂不可用"}
	default:
		return &HTTPError{Status: 500, Code: "playground_asset_store_failed", Message: "视频素材读写失败"}
	}
}
