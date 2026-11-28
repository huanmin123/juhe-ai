package playground

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

func (rt *playgroundRoutes) videoWorkbenchVersionCreate(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	body, err := readJSONBody(r, 128<<10)
	if err != nil {
		writeHTTPError(w, invalidRequest("无法读取版本"))
		return
	}
	var req struct {
		RequestID string  `json:"requestId"`
		Title     *string `json:"title,omitempty"`
		VideoWorkbenchInput
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || string(fields["title"]) == "null" || decodeWorkbenchManagementRequest(body, &req) != nil || !workbenchRequestID.MatchString(req.RequestID) {
		writeHTTPError(w, invalidRequest("版本请求或 requestId 无效"))
		return
	}
	req.RequestID = strings.ToLower(req.RequestID)
	intent, _ := json.Marshal(struct {
		Kind, ShotID string
		Request      any
	}{"save-version", r.PathValue("id"), req})
	digest := sha256.Sum256(intent)
	version, err := rt.deps.VideoWorkbench.CreateVideoVersion(r.Context(), scope.ViewerID, r.PathValue("id"), req.RequestID, hex.EncodeToString(digest[:]), req.VideoWorkbenchInput, req.Title)
	if err != nil {
		writeWorkbenchManagementError(w, err)
		return
	}
	writeOKPayload(w, workbenchGenerationDTO(version))
}

func (rt *playgroundRoutes) videoWorkbenchVersionDelete(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	if err := rt.deps.VideoWorkbench.DeleteVideoVersion(r.Context(), scope.ViewerID, r.PathValue("id")); err != nil {
		writeWorkbenchManagementError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt *playgroundRoutes) videoWorkbenchSetPatch(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	body, err := readJSONBody(r, 256<<10)
	if err != nil {
		writeHTTPError(w, invalidRequest("无法读取视频集更新请求"))
		return
	}
	var req struct {
		Name               *string                           `json:"name"`
		Brief              *string                           `json:"brief"`
		Script             *string                           `json:"script"`
		APIKeyID           *string                           `json:"apiKeyId"`
		ShotIDs            *[]string                         `json:"shotIds"`
		GenerationSettings *VideoWorkbenchGenerationSettings `json:"generationSettings"`
	}
	if err := decodeWorkbenchManagementRequest(body, &req); err != nil {
		writeHTTPError(w, invalidRequest("视频集更新请求无效"))
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || validateWorkbenchSetPatch(fields) != nil {
		writeHTTPError(w, invalidRequest("视频集字段必须是非 null 的合法值"))
		return
	}
	var expectedUpdatedAt *int64
	if req.APIKeyID != nil || req.GenerationSettings != nil {
		current, err := rt.deps.VideoWorkbench.GetSet(r.Context(), scope.ViewerID, r.PathValue("id"))
		if err != nil {
			writeWorkbenchManagementError(w, err)
			return
		}
		expectedUpdatedAt = &current.UpdatedAt
		keyID := current.APIKeyID
		settings := current.GenerationSettings
		if req.APIKeyID != nil {
			keyID = *req.APIKeyID
		}
		if req.GenerationSettings != nil {
			settings = req.GenerationSettings
		}
		if !sanitizeArtifactID(keyID) {
			writeHTTPError(w, invalidRequest("请选择有效的 API Key"))
			return
		}
		rows, httpErr := rt.resolveKeyModelRows(r.Context(), scope.ViewerID, keyID)
		if httpErr != nil {
			writeHTTPError(w, httpErr)
			return
		}
		if settings != nil && !validateVideoWorkbenchGenerationSettings(rows, settings) {
			writeHTTPError(w, invalidRequest("视频集生成设置与 API Key 或模型能力不兼容"))
			return
		}
	}
	set, err := rt.deps.VideoWorkbench.UpdateSet(r.Context(), scope.ViewerID, r.PathValue("id"), VideoWorkbenchSetPatch{
		Name: req.Name, Brief: req.Brief, Script: req.Script, APIKeyID: req.APIKeyID, ShotIDs: req.ShotIDs, GenerationSettings: req.GenerationSettings, ExpectedUpdatedAt: expectedUpdatedAt,
	})
	if err != nil {
		writeWorkbenchManagementError(w, err)
		return
	}
	writeOKPayload(w, map[string]any{"setId": set.ID, "name": set.Name, "brief": set.Brief, "script": set.Script, "apiKeyId": set.APIKeyID, "generationSettings": set.GenerationSettings, "updatedAt": set.UpdatedAt, "shotIds": workbenchShotIDs(set.Shots), "shots": workbenchShotSummaries(set.Shots)})
}

func validateVideoWorkbenchGenerationSettings(rows []KeyModelRow, settings *VideoWorkbenchGenerationSettings) bool {
	if settings == nil || settings.AspectRatio == "adaptive" || settings.DurationMin <= 0 || settings.DurationMax <= 0 || !storyboardTextModelAvailable(rows, settings.TextModelID) {
		return false
	}
	for _, model := range workbenchModels(rows) {
		if model.ModelID != settings.VideoModelID {
			continue
		}
		req := settings.storyboardRequest("", model.Params.Duration)
		_, err := storyboardDurationPlanOf(req, model)
		return err == nil && validWorkbenchParams(*req.VideoParams, model)
	}
	return false
}

func (rt *playgroundRoutes) videoWorkbenchSetDelete(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	if err := rt.deps.VideoWorkbench.DeleteSet(r.Context(), scope.ViewerID, r.PathValue("id")); err != nil {
		writeWorkbenchManagementError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt *playgroundRoutes) videoWorkbenchShotPatch(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	body, err := readJSONBody(r, 128<<10)
	if err != nil {
		writeHTTPError(w, invalidRequest("无法读取分镜草稿"))
		return
	}
	input, err := decodeWorkbenchShotDraft(body)
	if err != nil {
		writeHTTPError(w, invalidRequest("分镜草稿请求无效"))
		return
	}
	shot, err := rt.deps.VideoWorkbench.UpdateShotDraft(r.Context(), scope.ViewerID, r.PathValue("id"), input)
	if err != nil {
		writeWorkbenchManagementError(w, err)
		return
	}
	writeOKPayload(w, map[string]any{"shotId": shot.ID, "setId": shot.SetID, "sortIndex": shot.SortIndex, "draftInput": shot.Input, "latestGenerationId": shot.LatestGenerationID, "preferredGenerationId": shot.PreferredGenerationID, "updatedAt": shot.UpdatedAt})
}

func (rt *playgroundRoutes) videoWorkbenchShotCreate(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	body, err := readJSONBody(r, 128<<10)
	if err != nil {
		writeHTTPError(w, invalidRequest("无法读取分镜草稿"))
		return
	}
	var req struct {
		Title *string `json:"title"`
		VideoWorkbenchInput
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		writeHTTPError(w, invalidRequest("分镜草稿请求无效"))
		return
	}
	var input VideoWorkbenchInput
	var title *string
	if _, nested := fields["draftInput"]; nested {
		input, err = decodeWorkbenchShotDraft(body)
	} else {
		err = decodeWorkbenchManagementRequest(body, &req)
		input = req.VideoWorkbenchInput
		title = req.Title
	}
	if err != nil || (fields["title"] != nil && string(fields["title"]) == "null") {
		writeHTTPError(w, invalidRequest("分镜草稿请求无效"))
		return
	}
	shot, err := rt.deps.VideoWorkbench.CreateShot(r.Context(), scope.ViewerID, r.PathValue("id"), input, title)
	if err != nil {
		writeWorkbenchManagementError(w, err)
		return
	}
	writeOKPayload(w, map[string]any{"shotId": shot.ID, "setId": shot.SetID, "title": shot.Title, "sortIndex": shot.SortIndex, "draftInput": shot.Input, "latestGenerationId": shot.LatestGenerationID, "preferredGenerationId": shot.PreferredGenerationID, "updatedAt": shot.UpdatedAt})
}

func (rt *playgroundRoutes) videoWorkbenchShotDelete(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	if err := rt.deps.VideoWorkbench.DeleteShot(r.Context(), scope.ViewerID, r.PathValue("id")); err != nil {
		writeWorkbenchManagementError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeWorkbenchManagementError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrVideoWorkbenchInvalidUpdate):
		writeHTTPError(w, invalidRequest("视频集字段无效或未提供可更新字段"))
	case errors.Is(err, ErrVideoWorkbenchInvalidOrder):
		writeHTTPError(w, invalidRequest("分镜顺序固定，不支持调整"))
	case errors.Is(err, ErrVideoWorkbenchSetNotDeletable):
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_set_not_deletable", Message: "视频集中仍有提交中或处理中的生成任务"})
	case errors.Is(err, ErrVideoWorkbenchShotNotDeletable):
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_shot_not_deletable", Message: "分镜仍有提交中或处理中的生成任务"})
	case errors.Is(err, ErrVideoWorkbenchLastVersion):
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_last_version", Message: "每个分镜至少保留一个版本"})
	case errors.Is(err, ErrVideoWorkbenchVersionActive):
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_version_active", Message: "版本正在生成或受理状态未知，不能删除"})
	case errors.Is(err, ErrVideoWorkbenchGenerationInUse):
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_generation_in_use", Message: "该分镜的尾帧仍被其他活动分镜引用，请先解除引用"})
	default:
		writeWorkbenchStoreError(w, err)
	}
}

func workbenchShotSummaries(shots []VideoWorkbenchShot) []map[string]any {
	out := make([]map[string]any, 0, len(shots))
	for _, shot := range shots {
		out = append(out, map[string]any{"shotId": shot.ID, "sortIndex": shot.SortIndex})
	}
	return out
}

func workbenchShotIDs(shots []VideoWorkbenchShot) []string {
	out := make([]string, 0, len(shots))
	for _, shot := range shots {
		out = append(out, shot.ID)
	}
	return out
}

func decodeWorkbenchShotDraft(body []byte) (VideoWorkbenchInput, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return VideoWorkbenchInput{}, err
	}
	if fields == nil {
		return VideoWorkbenchInput{}, errors.New("draft input must be a JSON object")
	}
	if _, nested := fields["draftInput"]; nested {
		var req struct {
			DraftInput *VideoWorkbenchInput `json:"draftInput"`
		}
		if err := decodeWorkbenchManagementRequest(body, &req); err != nil || req.DraftInput == nil {
			return VideoWorkbenchInput{}, errors.New("invalid nested draft input")
		}
		return *req.DraftInput, nil
	}
	var input VideoWorkbenchInput
	if err := decodeWorkbenchManagementRequest(body, &input); err != nil {
		return VideoWorkbenchInput{}, err
	}
	return input, nil
}

func decodeWorkbenchManagementRequest(body []byte, target any) error {
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("request contains trailing JSON")
	}
	return nil
}

func validateWorkbenchSetPatch(req map[string]json.RawMessage) error {
	if len(req) == 0 {
		return errors.New("empty update")
	}
	for key, value := range req {
		if key == "shotIds" {
			return errors.New("shot ordering is fixed")
		}
		if len(value) == 0 || string(value) == "null" {
			return errors.New("null update")
		}
		if key == "name" || key == "brief" || key == "script" || key == "apiKeyId" {
			var text string
			if json.Unmarshal(value, &text) != nil {
				return errors.New("string expected")
			}
		}
	}
	return nil
}
