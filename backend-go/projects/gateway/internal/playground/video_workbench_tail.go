package playground

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net/http"
	"time"
)

const workbenchTailTable = "juhe_business.playground_video_tail_frames"
const workbenchTailMaxBytes = 5 << 20
const workbenchTailTTL = 7 * 24 * time.Hour

func decodeWorkbenchTail(data []byte) (image.Config, string, error) {
	const maxPixels = 40_000_000
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	mime := sniffImageMIME(data)
	if err != nil || (format != "jpeg" && format != "png") || mime != "image/"+format ||
		config.Width <= 0 || config.Height <= 0 || config.Width > maxPixels || config.Height > maxPixels/config.Width {
		return image.Config{}, "", errors.New("invalid tail frame image")
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return image.Config{}, "", err
	}
	return config, mime, nil
}

func (rt *playgroundRoutes) cacheWorkbenchTail(ctx context.Context, scope Scope, g VideoWorkbenchGeneration) error {
	if g.Status != "completed" || !g.Input.Params.ReturnLastFrame || !videosJobIDPattern.MatchString(g.MediaJobID) {
		return ErrVideoWorkbenchNotFound
	}
	res, err := rt.deps.Dispatch.Dispatch(context.WithValue(ctx, videoWorkbenchTailContextKey{}, true), DispatchRequest{
		APIKeyID: g.Input.APIKeyID, OwnerID: scope.ViewerID, RemoteAddr: scope.RemoteAddr,
		Path: workbenchVideoPath + "/" + g.MediaJobID + "/content", Method: http.MethodGet,
	})
	if err != nil {
		return err
	}
	if res == nil {
		return ErrVideoWorkbenchNotFound
	}
	defer res.Body.Close()
	if res.Status != http.StatusOK {
		return ErrVideoWorkbenchNotFound
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, workbenchTailMaxBytes+1))
	if err != nil {
		return err
	}
	if len(data) > workbenchTailMaxBytes {
		return errors.New("invalid tail frame")
	}
	_, mime, err := decodeWorkbenchTail(data)
	if err != nil {
		return err
	}
	db := rt.deps.VideoWorkbench.db
	now := time.Now()
	if _, err = db.ExecContext(ctx, `DELETE FROM `+workbenchTailTable+` WHERE system_account_id=$1 AND expires_at<=$2`, scope.ViewerID, now.UnixMilli()); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO `+workbenchTailTable+` (system_account_id,generation_id,mime_type,data,expires_at) VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, scope.ViewerID, g.ID, mime, data, now.Add(workbenchTailTTL).UnixMilli())
	return err
}

func (rt *playgroundRoutes) readWorkbenchTail(ctx context.Context, viewer, setID, generationID string) (decodedImage, error) {
	var image decodedImage
	err := rt.deps.VideoWorkbench.db.QueryRowContext(ctx, `SELECT tail.mime_type, tail.data FROM `+workbenchTailTable+` tail JOIN `+videoWorkbenchGenerationsTable+` g ON g.system_account_id=tail.system_account_id AND g.id=tail.generation_id
		WHERE g.system_account_id=$1 AND g.set_id=$2 AND g.id=$3 AND tail.expires_at>$4`, viewer, setID, generationID, time.Now().UnixMilli()).Scan(&image.MIME, &image.Data)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrVideoWorkbenchNotFound
	}
	return image, err
}

func (rt *playgroundRoutes) hasWorkbenchTail(ctx context.Context, viewer, generationID string) bool {
	var found bool
	_ = rt.deps.VideoWorkbench.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+workbenchTailTable+` WHERE system_account_id=$1 AND generation_id=$2 AND expires_at>$3)`, viewer, generationID, time.Now().UnixMilli()).Scan(&found)
	return found
}

func (rt *playgroundRoutes) videoWorkbenchTail(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	g, err := rt.deps.VideoWorkbench.GetGeneration(r.Context(), scope.ViewerID, r.PathValue("id"))
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	image, err := rt.readWorkbenchTail(r.Context(), scope.ViewerID, g.SetID, g.ID)
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	w.Header().Set("Content-Type", image.MIME)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(image.Data)
}

// videoWorkbenchTailUpload stores a user-supplied tail frame for a completed
// generation. The frame is scoped to the exact generation and never becomes a
// shared video-set asset.
func (rt *playgroundRoutes) videoWorkbenchTailUpload(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	g, err := rt.deps.VideoWorkbench.GetGeneration(r.Context(), scope.ViewerID, r.PathValue("id"))
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if g.Status != "completed" {
		writeHTTPError(w, &HTTPError{Status: http.StatusConflict, Code: "playground_tail_generation_not_completed", Message: "只有已完成的视频版本可以补传尾帧"})
		return
	}
	model, supported := workbenchModelCapability(g.Input.ModelID)
	if !supported || !model.SupportsFirstFrame {
		writeHTTPError(w, &HTTPError{Status: http.StatusConflict, Code: "playground_tail_first_frame_unsupported", Message: "当前型号不支持首帧续接"})
		return
	}
	if rt.hasWorkbenchTail(r.Context(), scope.ViewerID, g.ID) {
		writeHTTPError(w, &HTTPError{Status: http.StatusConflict, Code: "playground_tail_already_exists", Message: "该版本已经有可用尾帧"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, workbenchTailMaxBytes+1<<10)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeHTTPError(w, invalidRequest("尾帧上传请求无效或超过大小限制"))
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeHTTPError(w, invalidRequest("请选择尾帧图片"))
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, workbenchTailMaxBytes+1))
	if err != nil || len(data) > workbenchTailMaxBytes {
		writeHTTPError(w, invalidRequest("尾帧图片不能超过 5 MiB"))
		return
	}
	config, mime, err := decodeWorkbenchTail(data)
	if err != nil {
		writeHTTPError(w, invalidRequest("尾帧必须是有效的 PNG 或 JPEG 图片"))
		return
	}
	if g.Input.Params.AspectRatio != "adaptive" {
		var width, height int
		if _, err := fmt.Sscanf(g.Input.Params.AspectRatio, "%d:%d", &width, &height); err != nil || width <= 0 || height <= 0 || math.Abs(float64(config.Width)*float64(height)-float64(config.Height)*float64(width)) > float64(max(width, height)) {
			writeHTTPError(w, invalidRequest("尾帧图片画幅需与视频版本一致"))
			return
		}
	}
	now := time.Now()
	result, err := rt.deps.VideoWorkbench.db.ExecContext(r.Context(), `INSERT INTO `+workbenchTailTable+` (system_account_id,generation_id,mime_type,data,expires_at) VALUES($1,$2,$3,$4,$5) ON CONFLICT (system_account_id,generation_id) DO UPDATE SET mime_type=EXCLUDED.mime_type,data=EXCLUDED.data,expires_at=EXCLUDED.expires_at WHERE `+workbenchTailTable+`.expires_at<=$6`, scope.ViewerID, g.ID, mime, data, int64(math.MaxInt64), now.UnixMilli())
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if affected, affectedErr := result.RowsAffected(); affectedErr != nil {
		writeWorkbenchStoreError(w, affectedErr)
		return
	} else if affected == 0 {
		writeHTTPError(w, &HTTPError{Status: http.StatusConflict, Code: "playground_tail_already_exists", Message: "该版本已经有可用尾帧"})
		return
	}
	dto, err := rt.workbenchGenerationWithContent(r.Context(), scope.ViewerID, g)
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	writeOKPayload(w, dto)
}
