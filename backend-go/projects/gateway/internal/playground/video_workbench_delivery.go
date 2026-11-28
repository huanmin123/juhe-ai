package playground

// §12 成片交付：视频完成后把内容以 PostgreSQL 分块形式固定到 generation，
// 使历史版本不再依赖上游链接或原始 Key。该文件只提供存储与 handler helper；
// 路由注册和 DTO 投影由组合方负责。

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	videoWorkbenchArtifactsTable      = "juhe_business.playground_video_artifacts"
	videoWorkbenchArtifactChunksTable = "juhe_business.playground_video_artifact_chunks"
	videoWorkbenchArtifactChunkBytes  = int64(1 << 20)
	videoWorkbenchArtifactMaxBytes    = int64(256 << 20)
	videoWorkbenchOwnerMaxBytes       = int64(4 << 30)
	videoWorkbenchExportMaxBytes      = int64(1 << 30)
	videoWorkbenchArtifactMimeMaxSize = 128
)

var (
	ErrVideoWorkbenchArtifactNotFound = errors.New("video workbench archived artifact not found")
	ErrVideoWorkbenchArtifactNotReady = errors.New("video workbench generation is not ready for archive")
	ErrVideoWorkbenchArtifactTooLarge = errors.New("video workbench archived artifact is too large")
	ErrVideoWorkbenchArtifactQuota    = errors.New("video workbench archived artifact quota exceeded")
	ErrVideoWorkbenchArtifactInvalid  = errors.New("video workbench archived artifact is invalid")
	ErrVideoWorkbenchPreferredInvalid = errors.New("video workbench preferred generation is invalid")
	ErrVideoWorkbenchExportNotReady   = errors.New("video workbench export is not ready")
)

// Values are intentionally bounded by constants above. Chunked bytea avoids a
// new deploy volume while keeping individual SQL parameters and reads bounded.
type VideoWorkbenchArtifact struct {
	ViewerID, GenerationID, SetID, ShotID string
	MimeType, Checksum                    string
	ByteSize                              int64
	ChunkCount                            int
	CreatedAt                             int64
	InputTailMIME                         string
	InputTailData                         []byte
}

type videoWorkbenchArtifactReader struct {
	rows      *sql.Rows
	current   []byte
	position  int
	expected  int
	readError error
	closed    bool
}

func (r *videoWorkbenchArtifactReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, io.ErrClosedPipe
	}
	for len(r.current) == 0 {
		if r.readError != nil {
			return 0, r.readError
		}
		if !r.rows.Next() {
			if err := r.rows.Err(); err != nil {
				r.readError = err
				return 0, err
			}
			return 0, io.EOF
		}
		var index int
		var data []byte
		if err := r.rows.Scan(&index, &data); err != nil {
			r.readError = err
			return 0, err
		}
		if index != r.expected {
			r.readError = ErrVideoWorkbenchArtifactInvalid
			return 0, r.readError
		}
		r.expected++
		r.current = data
	}
	n := copy(p, r.current[r.position:])
	r.position += n
	if r.position == len(r.current) {
		r.current = nil
		r.position = 0
	}
	return n, nil
}

func (r *videoWorkbenchArtifactReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	return r.rows.Close()
}

func videoWorkbenchArtifactMIME(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > videoWorkbenchArtifactMimeMaxSize {
		return "", ErrVideoWorkbenchArtifactInvalid
	}
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil || !strings.HasPrefix(strings.ToLower(mediaType), "video/") {
		return "", ErrVideoWorkbenchArtifactInvalid
	}
	return mediaType, nil
}

func videoWorkbenchArtifactLength(length string) (int64, error) {
	if strings.TrimSpace(length) == "" {
		return -1, nil
	}
	n, err := strconv.ParseInt(strings.TrimSpace(length), 10, 64)
	if err != nil || n < 0 {
		return -1, ErrVideoWorkbenchArtifactInvalid
	}
	return n, nil
}

func (s *PGVideoWorkbenchStore) getVideoWorkbenchArtifact(ctx context.Context, viewerID, generationID string) (VideoWorkbenchArtifact, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchArtifact{}, err
	}
	if !s.available() {
		return VideoWorkbenchArtifact{}, ErrVideoWorkbenchStoreUnavailable
	}
	var a VideoWorkbenchArtifact
	err := s.db.QueryRowContext(ctx, `SELECT system_account_id,generation_id,set_id,shot_id,mime_type,byte_size,checksum,chunk_count,created_at,input_tail_mime,input_tail_data FROM `+videoWorkbenchArtifactsTable+` WHERE system_account_id=$1 AND generation_id=$2`, viewerID, generationID).
		Scan(&a.ViewerID, &a.GenerationID, &a.SetID, &a.ShotID, &a.MimeType, &a.ByteSize, &a.Checksum, &a.ChunkCount, &a.CreatedAt, &a.InputTailMIME, &a.InputTailData)
	if errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactNotFound
	}
	return a, err
}

func (s *PGVideoWorkbenchStore) hasVideoWorkbenchArtifact(ctx context.Context, viewerID, generationID string) (bool, error) {
	_, err := s.getVideoWorkbenchArtifact(ctx, viewerID, generationID)
	if errors.Is(err, ErrVideoWorkbenchArtifactNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// openVideoWorkbenchArtifact returns an ordered, bounded DB stream. The caller
// owns Close; no video bytes are accumulated in gateway memory.
func (s *PGVideoWorkbenchStore) openVideoWorkbenchArtifact(ctx context.Context, viewerID, generationID string) (io.ReadCloser, VideoWorkbenchArtifact, error) {
	a, err := s.getVideoWorkbenchArtifact(ctx, viewerID, generationID)
	if err != nil {
		return nil, VideoWorkbenchArtifact{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT chunk_index,data FROM `+videoWorkbenchArtifactChunksTable+` WHERE system_account_id=$1 AND generation_id=$2 ORDER BY chunk_index`, viewerID, generationID)
	if err != nil {
		return nil, VideoWorkbenchArtifact{}, err
	}
	return &videoWorkbenchArtifactReader{rows: rows}, a, nil
}

// archiveVideoWorkbenchArtifact streams one completed upstream response into a
// transaction. Existing rows are immutable and make retries idempotent.
func (s *PGVideoWorkbenchStore) archiveVideoWorkbenchArtifact(ctx context.Context, viewerID string, g VideoWorkbenchGeneration, body io.Reader, contentType string, declaredLength int64) (VideoWorkbenchArtifact, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return VideoWorkbenchArtifact{}, err
	}
	if g.Status != "completed" || strings.TrimSpace(g.MediaJobID) == "" {
		return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactNotReady
	}
	mimeType, err := videoWorkbenchArtifactMIME(contentType)
	if err != nil {
		return VideoWorkbenchArtifact{}, err
	}
	if declaredLength > videoWorkbenchArtifactMaxBytes {
		return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactTooLarge
	}
	if !s.available() {
		return VideoWorkbenchArtifact{}, ErrVideoWorkbenchStoreUnavailable
	}
	if existing, err := s.getVideoWorkbenchArtifact(ctx, viewerID, g.ID); err == nil {
		return existing, nil
	} else if !errors.Is(err, ErrVideoWorkbenchArtifactNotFound) {
		return VideoWorkbenchArtifact{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VideoWorkbenchArtifact{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "video-artifact:"+viewerID); err != nil {
		return VideoWorkbenchArtifact{}, err
	}
	if err := lockVideoWorkbenchSet(ctx, tx, viewerID, g.SetID); err != nil {
		return VideoWorkbenchArtifact{}, err
	}
	var actualStatus string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND set_id=$2 AND shot_id=$3 AND id=$4`, viewerID, g.SetID, g.ShotID, g.ID).Scan(&actualStatus); errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchArtifact{}, ErrVideoWorkbenchNotFound
	} else if err != nil {
		return VideoWorkbenchArtifact{}, err
	} else if actualStatus != "completed" {
		return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactNotReady
	}
	var existing VideoWorkbenchArtifact
	err = tx.QueryRowContext(ctx, `SELECT system_account_id,generation_id,set_id,shot_id,mime_type,byte_size,checksum,chunk_count,created_at,input_tail_mime,input_tail_data FROM `+videoWorkbenchArtifactsTable+` WHERE system_account_id=$1 AND generation_id=$2 FOR UPDATE`, viewerID, g.ID).
		Scan(&existing.ViewerID, &existing.GenerationID, &existing.SetID, &existing.ShotID, &existing.MimeType, &existing.ByteSize, &existing.Checksum, &existing.ChunkCount, &existing.CreatedAt, &existing.InputTailMIME, &existing.InputTailData)
	if err == nil {
		if err := tx.Commit(); err != nil {
			return VideoWorkbenchArtifact{}, err
		}
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return VideoWorkbenchArtifact{}, err
	}
	var ownerBytes int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(byte_size + octet_length(input_tail_data)),0) FROM `+videoWorkbenchArtifactsTable+` WHERE system_account_id=$1`, viewerID).Scan(&ownerBytes); err != nil {
		return VideoWorkbenchArtifact{}, err
	}
	id := g.ID
	if id == "" || g.SetID == "" || g.ShotID == "" {
		return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactInvalid
	}
	var tailMIME string
	tailData := []byte{}
	if frame := g.Input.Inputs.FirstFrame; frame != nil && frame.Source == "generation_last_frame" {
		err := tx.QueryRowContext(ctx, `SELECT input_tail_mime,input_tail_data FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND set_id=$2 AND id=$3`, viewerID, g.SetID, g.ID).Scan(&tailMIME, &tailData)
		if err != nil {
			return VideoWorkbenchArtifact{}, err
		}
		// Historical attempts created before input snapshots existed can be
		// recovered while their source tail is still live; never fabricate it.
		if len(tailData) == 0 && tailMIME == "" {
			err = tx.QueryRowContext(ctx, `SELECT t.mime_type,t.data FROM `+workbenchTailTable+` t JOIN `+videoWorkbenchGenerationsTable+` source ON source.system_account_id=t.system_account_id AND source.id=t.generation_id WHERE t.system_account_id=$1 AND source.set_id=$2 AND t.generation_id=$3 AND t.expires_at>$4 FOR SHARE OF t`, viewerID, g.SetID, frame.SourceGenerationID, time.Now().UnixMilli()).Scan(&tailMIME, &tailData)
			if errors.Is(err, sql.ErrNoRows) {
				return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactInvalid
			}
			if err != nil {
				return VideoWorkbenchArtifact{}, err
			}
		}
		if len(tailData) == 0 || len(tailData) > workbenchTailMaxBytes || sniffImageMIME(tailData) != tailMIME {
			return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactInvalid
		}
	}
	now := time.Now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+videoWorkbenchArtifactsTable+` (system_account_id,generation_id,set_id,shot_id,mime_type,byte_size,checksum,chunk_count,created_at,input_tail_mime,input_tail_data) VALUES($1,$2,$3,$4,$5,0,'',0,$6,$7,$8)`, viewerID, g.ID, g.SetID, g.ShotID, mimeType, now, tailMIME, tailData); err != nil {
		return VideoWorkbenchArtifact{}, err
	}
	hash := sha256.New()
	buf := make([]byte, videoWorkbenchArtifactChunkBytes)
	var total int64
	var chunks int
	for {
		n, readErr := io.ReadFull(body, buf)
		if readErr == io.EOF {
			break
		}
		if readErr != nil && readErr != io.ErrUnexpectedEOF {
			return VideoWorkbenchArtifact{}, readErr
		}
		if n == 0 {
			if readErr == io.ErrUnexpectedEOF {
				break
			}
			return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactInvalid
		}
		if total > videoWorkbenchArtifactMaxBytes-int64(n) {
			return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactTooLarge
		}
		if ownerBytes > videoWorkbenchOwnerMaxBytes-total-int64(n)-int64(len(tailData)) {
			return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactQuota
		}
		chunk := buf[:n]
		if chunks == 0 {
			detected := http.DetectContentType(chunk)
			if !strings.HasPrefix(detected, "video/") || detected != mimeType {
				return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactInvalid
			}
		}
		if _, err := hash.Write(chunk); err != nil {
			return VideoWorkbenchArtifact{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+videoWorkbenchArtifactChunksTable+` (system_account_id,generation_id,chunk_index,data) VALUES($1,$2,$3,$4)`, viewerID, g.ID, chunks, chunk); err != nil {
			return VideoWorkbenchArtifact{}, err
		}
		total += int64(n)
		chunks++
		if readErr == io.ErrUnexpectedEOF {
			break
		}
	}
	if total == 0 || (declaredLength >= 0 && declaredLength != total) {
		return VideoWorkbenchArtifact{}, ErrVideoWorkbenchArtifactInvalid
	}
	checksum := hex.EncodeToString(hash.Sum(nil))
	if _, err := tx.ExecContext(ctx, `UPDATE `+videoWorkbenchArtifactsTable+` SET byte_size=$3,checksum=$4,chunk_count=$5 WHERE system_account_id=$1 AND generation_id=$2`, viewerID, g.ID, total, checksum, chunks); err != nil {
		return VideoWorkbenchArtifact{}, err
	}
	if err := tx.Commit(); err != nil {
		return VideoWorkbenchArtifact{}, err
	}
	return VideoWorkbenchArtifact{ViewerID: viewerID, GenerationID: g.ID, SetID: g.SetID, ShotID: g.ShotID, MimeType: mimeType, ByteSize: total, Checksum: checksum, ChunkCount: chunks, CreatedAt: now, InputTailMIME: tailMIME, InputTailData: tailData}, nil
}

func (rt *playgroundRoutes) cacheWorkbenchVideo(ctx context.Context, scope Scope, g VideoWorkbenchGeneration) error {
	if g.Status != "completed" || !videosJobIDPattern.MatchString(g.MediaJobID) {
		return ErrVideoWorkbenchArtifactNotReady
	}
	if rt == nil || rt.deps == nil || rt.deps.VideoWorkbench == nil || rt.deps.Dispatch == nil {
		return ErrVideoWorkbenchStoreUnavailable
	}
	if found, err := rt.deps.VideoWorkbench.hasVideoWorkbenchArtifact(ctx, scope.ViewerID, g.ID); err != nil {
		return err
	} else if found {
		return nil
	}
	res, err := rt.deps.Dispatch.Dispatch(WithWorkbenchVideoCreate(ctx), DispatchRequest{
		APIKeyID: g.Input.APIKeyID, OwnerID: scope.ViewerID, RemoteAddr: scope.RemoteAddr,
		Path: workbenchVideoPath + "/" + g.MediaJobID + "/content", Method: http.MethodGet,
		Headers: map[string]string{"accept": "*/*"},
	})
	if err != nil {
		return err
	}
	if res == nil || res.Body == nil {
		return ErrVideoWorkbenchArtifactInvalid
	}
	defer res.Body.Close()
	if res.Status != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, videoMetaMaxBytes))
		return workbenchMediaHTTPError("视频取回", res.Status, raw)
	}
	declared, err := videoWorkbenchArtifactLength(res.Header.Get("Content-Length"))
	if err != nil {
		return err
	}
	_, err = rt.deps.VideoWorkbench.archiveVideoWorkbenchArtifact(ctx, scope.ViewerID, g, res.Body, res.Header.Get("Content-Type"), declared)
	return err
}

// serveWorkbenchArchivedContent returns handled=false only when no artifact is
// present. Once an artifact exists, the old Key/content path must never run.
func (rt *playgroundRoutes) serveWorkbenchArchivedContent(w http.ResponseWriter, r *http.Request, scope Scope, g VideoWorkbenchGeneration) (bool, error) {
	if rt == nil || rt.deps == nil || rt.deps.VideoWorkbench == nil {
		return false, nil
	}
	reader, artifact, err := rt.deps.VideoWorkbench.openVideoWorkbenchArtifact(r.Context(), scope.ViewerID, g.ID)
	if errors.Is(err, ErrVideoWorkbenchArtifactNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer reader.Close()
	w.Header().Set("Content-Type", artifact.MimeType)
	w.Header().Set("Content-Length", strconv.FormatInt(artifact.ByteSize, 10))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=shot-version-%d.mp4", g.AttemptNo))
	}
	w.WriteHeader(http.StatusOK)
	_, err = io.Copy(w, reader)
	return true, err
}

func (rt *playgroundRoutes) videoWorkbenchArchive(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	g, err := rt.deps.VideoWorkbench.GetGeneration(r.Context(), scope.ViewerID, r.PathValue("id"))
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if err := rt.cacheWorkbenchVideo(r.Context(), scope, g); err != nil {
		writeWorkbenchDeliveryError(w, err)
		return
	}
	writeOKPayload(w, map[string]any{"archived": true, "generationId": g.ID})
}

func writeWorkbenchDeliveryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrVideoWorkbenchArtifactNotReady):
		writeHTTPError(w, &HTTPError{Status: http.StatusConflict, Code: "playground_video_not_ready", Message: "该版本尚未完成，暂不能归档"})
	case errors.Is(err, ErrVideoWorkbenchArtifactQuota), errors.Is(err, ErrVideoWorkbenchArtifactTooLarge):
		writeHTTPError(w, &HTTPError{Status: http.StatusRequestEntityTooLarge, Code: "playground_video_archive_too_large", Message: "视频归档容量已达上限"})
	case errors.Is(err, ErrVideoWorkbenchArtifactInvalid):
		writeHTTPError(w, &HTTPError{Status: http.StatusBadGateway, Code: "playground_video_archive_invalid", Message: "上游视频内容无效，归档未完成"})
	case errors.Is(err, ErrVideoWorkbenchStoreUnavailable):
		writeHTTPError(w, &HTTPError{Status: http.StatusServiceUnavailable, Code: codeEndpointDegraded, Message: "视频归档存储暂不可用"})
	default:
		var httpErr *HTTPError
		if errors.As(err, &httpErr) {
			writeHTTPError(w, httpErr)
			return
		}
		writeHTTPError(w, &HTTPError{Status: http.StatusBadGateway, Code: codeDispatchFailed, Message: "视频归档失败，请稍后重试"})
	}
}

func (s *PGVideoWorkbenchStore) SetPreferredGeneration(ctx context.Context, viewerID, shotID, generationID string) error {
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
	if err := tx.QueryRowContext(ctx, `SELECT set_id FROM `+videoWorkbenchShotsTable+` WHERE system_account_id=$1 AND id=$2`, viewerID, shotID).Scan(&setID); errors.Is(err, sql.ErrNoRows) {
		return ErrVideoWorkbenchNotFound
	} else if err != nil {
		return err
	}
	if err := lockVideoWorkbenchSet(ctx, tx, viewerID, setID); err != nil {
		return err
	}
	if generationID != "" {
		var status string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM `+videoWorkbenchGenerationsTable+` WHERE system_account_id=$1 AND set_id=$2 AND shot_id=$3 AND id=$4 AND status<>'deleted'`, viewerID, setID, shotID, generationID).Scan(&status); errors.Is(err, sql.ErrNoRows) {
			return ErrVideoWorkbenchPreferredInvalid
		} else if err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE `+videoWorkbenchShotsTable+` SET preferred_generation_id=$3,updated_at=$4 WHERE system_account_id=$1 AND set_id=$5 AND id=$2`, viewerID, shotID, generationID, time.Now().UnixMilli(), setID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrVideoWorkbenchNotFound
	}
	return tx.Commit()
}

func (s *PGVideoWorkbenchStore) PreferredGenerationID(ctx context.Context, viewerID, shotID string) (string, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return "", err
	}
	if !s.available() {
		return "", ErrVideoWorkbenchStoreUnavailable
	}
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT preferred_generation_id FROM `+videoWorkbenchShotsTable+` WHERE system_account_id=$1 AND id=$2`, viewerID, shotID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrVideoWorkbenchNotFound
	}
	return id, err
}

func (rt *playgroundRoutes) videoWorkbenchPreferred(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	body, err := readJSONBody(r, 16<<10)
	if err != nil {
		writeHTTPError(w, invalidRequest("版本采纳请求无效"))
		return
	}
	var req struct {
		GenerationID *string `json:"generationId"`
	}
	if err := decodeWorkbenchManagementRequest(body, &req); err != nil || req.GenerationID == nil {
		writeHTTPError(w, invalidRequest("版本采纳请求无效"))
		return
	}
	id := strings.TrimSpace(*req.GenerationID)
	if err := rt.deps.VideoWorkbench.SetPreferredGeneration(r.Context(), scope.ViewerID, r.PathValue("id"), id); err != nil {
		if errors.Is(err, ErrVideoWorkbenchPreferredInvalid) {
			writeHTTPError(w, &HTTPError{Status: http.StatusConflict, Code: "playground_preferred_generation_invalid", Message: "只能采纳同一分镜中已归档的完成版本"})
			return
		}
		writeWorkbenchStoreError(w, err)
		return
	}
	writeOKPayload(w, map[string]any{"shotId": r.PathValue("id"), "preferredGenerationId": id})
}

type VideoWorkbenchExportShot struct {
	ShotID       string   `json:"shotId"`
	SortIndex    int      `json:"sortIndex"`
	GenerationID string   `json:"generationId,omitempty"`
	AttemptNo    int      `json:"attemptNo,omitempty"`
	Ready        bool     `json:"ready"`
	Issues       []string `json:"issues,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

type VideoWorkbenchExportPreview struct {
	Ready bool                       `json:"ready"`
	Shots []VideoWorkbenchExportShot `json:"shots"`
}

func (s *PGVideoWorkbenchStore) exportPreview(ctx context.Context, viewerID, setID string) (VideoWorkbenchSet, VideoWorkbenchExportPreview, error) {
	set, err := s.GetSet(ctx, viewerID, setID)
	if err != nil {
		return VideoWorkbenchSet{}, VideoWorkbenchExportPreview{}, err
	}
	preview := VideoWorkbenchExportPreview{Ready: true, Shots: make([]VideoWorkbenchExportShot, 0, len(set.Shots))}
	var exportBytes int64
	var previousGenerationID string
	for _, shot := range set.Shots {
		item := VideoWorkbenchExportShot{ShotID: shot.ID, SortIndex: shot.SortIndex, Ready: true}
		preferred := shot.PreferredGenerationID
		var chosen *VideoWorkbenchGeneration
		if preferred != "" {
			for i := range shot.Generations {
				if shot.Generations[i].ID == preferred {
					chosen = &shot.Generations[i]
					break
				}
			}
			if chosen == nil {
				item.Issues = append(item.Issues, "采纳版本不存在")
			}
		} else if len(shot.Generations) > 0 {
			chosen = &shot.Generations[0]
		}
		if chosen == nil {
			item.Issues = append(item.Issues, "分镜尚无生成版本")
		} else {
			item.GenerationID, item.AttemptNo = chosen.ID, chosen.AttemptNo
			if frame := chosen.Input.Inputs.FirstFrame; set.GenerationSettings != nil && frame != nil && frame.Source == "generation_last_frame" && frame.SourceGenerationID != previousGenerationID {
				item.Warnings = append(item.Warnings, "本镜使用的尾帧与上一镜当前选定版本不同")
			}
			if chosen.Status != "completed" {
				item.Issues = append(item.Issues, "生成尚未完成")
			}
			artifact, err := s.getVideoWorkbenchArtifact(ctx, viewerID, chosen.ID)
			if errors.Is(err, ErrVideoWorkbenchArtifactNotFound) {
				item.Issues = append(item.Issues, "视频尚未归档")
			} else if err != nil {
				return VideoWorkbenchSet{}, VideoWorkbenchExportPreview{}, err
			} else {
				exportBytes += artifact.ByteSize + int64(len(artifact.InputTailData))
				if frame := chosen.Input.Inputs.FirstFrame; frame != nil && frame.Source == "generation_last_frame" && len(artifact.InputTailData) == 0 {
					item.Issues = append(item.Issues, "引用尾帧不可用")
				}
			}
			assets := make(map[string]bool, len(chosen.Input.AssetSnapshots))
			for _, snapshot := range chosen.Input.AssetSnapshots {
				if assets[snapshot.ID] {
					continue
				}
				assets[snapshot.ID] = true
				var size int64
				err := s.db.QueryRowContext(ctx, `SELECT byte_size FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND id=$3`, viewerID, setID, snapshot.ID).Scan(&size)
				if errors.Is(err, sql.ErrNoRows) {
					item.Issues = append(item.Issues, "引用素材不可用")
				} else if err != nil {
					return VideoWorkbenchSet{}, VideoWorkbenchExportPreview{}, err
				} else {
					exportBytes += size
				}
			}
			for id := range chosen.Input.Inputs.assetRoles() {
				if !assets[id] {
					item.Issues = append(item.Issues, "引用素材快照不可用")
				}
			}
		}
		if exportBytes > videoWorkbenchExportMaxBytes {
			item.Issues = append(item.Issues, "导出内容超过容量上限")
		}
		item.Ready = len(item.Issues) == 0
		if !item.Ready {
			preview.Ready = false
		}
		preview.Shots = append(preview.Shots, item)
		previousGenerationID = item.GenerationID
	}
	return set, preview, nil
}

func (rt *playgroundRoutes) videoWorkbenchExportPreview(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	_, preview, err := rt.deps.VideoWorkbench.exportPreview(r.Context(), scope.ViewerID, r.PathValue("id"))
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	writeOKPayload(w, preview)
}

type videoWorkbenchZipManifest struct {
	SetID string                     `json:"setId"`
	Name  string                     `json:"name"`
	Shots []VideoWorkbenchExportShot `json:"shots"`
}

func (rt *playgroundRoutes) videoWorkbenchExport(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	store := rt.deps.VideoWorkbench
	if store == nil || !store.available() {
		writeWorkbenchStoreError(w, ErrVideoWorkbenchStoreUnavailable)
		return
	}
	// Serialize against edits/deletion for the duration of snapshot preparation.
	// The ZIP is fully staged before any HTTP success bytes are written.
	tx, err := store.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	defer tx.Rollback()
	if err = lockVideoWorkbenchSet(r.Context(), tx, scope.ViewerID, r.PathValue("id")); err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	set, preview, err := store.exportPreview(r.Context(), scope.ViewerID, r.PathValue("id"))
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if !preview.Ready || len(preview.Shots) == 0 {
		writeHTTPError(w, &HTTPError{Status: http.StatusConflict, Code: "playground_export_not_ready", Message: "视频集中仍有未准备好的分镜，暂不能导出"})
		return
	}
	file, err := os.CreateTemp("", "juhe-video-export-*.zip")
	if err != nil {
		writeWorkbenchDeliveryError(w, err)
		return
	}
	defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
	if err = rt.buildWorkbenchZIP(r.Context(), file, scope.ViewerID, set, preview); err != nil {
		writeWorkbenchDeliveryError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		writeWorkbenchDeliveryError(w, err)
		return
	}
	info, err := file.Stat()
	if err != nil {
		writeWorkbenchDeliveryError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": zipFilename(set.Name) + ".zip"}))
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, file)
}

func (rt *playgroundRoutes) buildWorkbenchZIP(ctx context.Context, out io.Writer, viewerID string, set VideoWorkbenchSet, preview VideoWorkbenchExportPreview) error {
	// Bound both the raw content and the staged ZIP including metadata.
	output := &limitedWorkbenchWriter{dst: out, remaining: videoWorkbenchExportMaxBytes + (16 << 20)}
	zw := zip.NewWriter(output)
	var total int64
	add := func(n int64) error {
		if n < 0 || n > videoWorkbenchExportMaxBytes-total {
			return ErrVideoWorkbenchArtifactTooLarge
		}
		total += n
		return nil
	}
	root := safeExportName(set.Name)
	writeFile := func(name string, data []byte) error {
		if err := add(int64(len(data))); err != nil {
			return err
		}
		part, err := zw.Create(path.Join(root, name))
		if err != nil {
			return err
		}
		_, err = part.Write(data)
		return err
	}
	if err := writeFile("剧本.md", []byte(set.Script)); err != nil {
		return err
	}
	manifestRaw, err := json.Marshal(videoWorkbenchZipManifest{SetID: set.ID, Name: set.Name, Shots: preview.Shots})
	if err != nil {
		return err
	}
	if err = writeFile("manifest.json", manifestRaw); err != nil {
		return err
	}
	usedShotNames := make(map[string]struct{}, len(preview.Shots))
	for _, p := range preview.Shots {
		var shot *VideoWorkbenchShot
		var selected *VideoWorkbenchGeneration
		for i := range set.Shots {
			if set.Shots[i].ID == p.ShotID {
				shot = &set.Shots[i]
				break
			}
		}
		if shot != nil {
			for i := range shot.Generations {
				if shot.Generations[i].ID == p.GenerationID {
					selected = &shot.Generations[i]
					break
				}
			}
		}
		if selected == nil {
			return ErrVideoWorkbenchExportNotReady
		}
		shotName := uniqueExportName(fmt.Sprintf("%03d-%s", shot.SortIndex+1, safeExportName(shot.Title)), usedShotNames)
		reader, artifact, err := rt.deps.VideoWorkbench.openVideoWorkbenchArtifact(ctx, viewerID, selected.ID)
		if err != nil {
			return err
		}
		if err = add(artifact.ByteSize); err != nil {
			_ = reader.Close()
			return err
		}
		ext := ".mp4"
		if artifact.MimeType == "video/webm" {
			ext = ".webm"
		}
		entry, err := zw.Create(path.Join(root, shotName, "video"+ext))
		if err != nil {
			_ = reader.Close()
			return err
		}
		digest := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(entry, digest), reader)
		closeErr := reader.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if n != artifact.ByteSize || hex.EncodeToString(digest.Sum(nil)) != artifact.Checksum {
			return ErrVideoWorkbenchArtifactInvalid
		}
		// Never export APIKeyID, media job IDs, or signed URLs.
		shotJSON, err := json.Marshal(map[string]any{"shotId": shot.ID, "sortIndex": shot.SortIndex, "title": shot.Title, "scriptExcerpt": shot.ScriptExcerpt, "generationId": selected.ID, "attemptNo": selected.AttemptNo, "modelId": selected.Input.ModelID, "promptParts": selected.Input.PromptParts, "params": selected.Input.Params, "media": selected.Input.Inputs, "assets": selected.Input.AssetSnapshots})
		if err != nil {
			return err
		}
		if err = writeFile(path.Join(shotName, "shot.json"), shotJSON); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, snapshot := range selected.Input.AssetSnapshots {
			if seen[snapshot.ID] {
				continue
			}
			seen[snapshot.ID] = true
			// Reference videos are stored as public URLs only; the manifest in
			// shot.json already records the URL and no bytes are exported.
			if snapshot.Category == "video" {
				continue
			}
			var data []byte
			var mimeType string
			err := rt.deps.VideoWorkbench.db.QueryRowContext(ctx, `SELECT mime_type,data FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND id=$3`, viewerID, set.ID, snapshot.ID).Scan(&mimeType, &data)
			if err != nil {
				return err
			}
			digest := sha256.Sum256(data)
			if hex.EncodeToString(digest[:]) != snapshot.Checksum {
				return ErrVideoWorkbenchArtifactInvalid
			}
			ext := workbenchExportExtension(mimeType)
			name := safeExportName(snapshot.Label) + "-" + safeExportName(snapshot.ID) + ext
			if err = writeFile(path.Join(shotName, "assets", name), data); err != nil {
				return err
			}
		}
		if frame := selected.Input.Inputs.FirstFrame; frame != nil && frame.Source == "generation_last_frame" {
			if len(artifact.InputTailData) == 0 {
				return ErrVideoWorkbenchExportNotReady
			}
			if err := writeFile(path.Join(shotName, "assets", "input-tail"+workbenchExportExtension(artifact.InputTailMIME)), artifact.InputTailData); err != nil {
				return err
			}
		}
	}
	return zw.Close()
}

type limitedWorkbenchWriter struct {
	dst       io.Writer
	remaining int64
}

func (w *limitedWorkbenchWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, ErrVideoWorkbenchArtifactTooLarge
	}
	n, err := w.dst.Write(p)
	w.remaining -= int64(n)
	return n, err
}

func workbenchExportExtension(mimeType string) string {
	switch mimeType {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "audio/wav", "audio/x-wav":
		return ".wav"
	case "audio/mpeg":
		return ".mp3"
	default:
		return ".bin"
	}
}

func safeExportName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "未命名"
	}
	var b strings.Builder
	for _, r := range value {
		if b.Len() >= 120 {
			break
		}
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			if r == '/' || r == '\\' || unicode.IsControl(r) {
				b.WriteByte('_')
			}
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Han, r) || r == '-' || r == '_' || r == '.' || unicode.IsSpace(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	result := strings.Trim(strings.Join(strings.Fields(b.String()), " "), ". ")
	if result == "" || result == "." || result == ".." {
		return "未命名"
	}
	return result
}

func uniqueExportName(name string, used map[string]struct{}) string {
	base := safeExportName(name)
	if _, ok := used[base]; !ok {
		used[base] = struct{}{}
		return base
	}
	for n := 2; ; n++ {
		candidate := base + "-" + strconv.Itoa(n)
		if _, ok := used[candidate]; !ok {
			used[candidate] = struct{}{}
			return candidate
		}
	}
}

func zipFilename(name string) string {
	name = safeExportName(name)
	if !utf8.ValidString(name) {
		return "video-set"
	}
	return name
}
