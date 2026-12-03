package playground

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaymedia"
)

const workbenchVideoPath = "/v1/video/generations"

var workbenchRequestID = regexp.MustCompile(`^[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

type videoWorkbenchModel struct {
	ModelID                     string               `json:"modelId"`
	ProviderCode                string               `json:"providerCode"`
	Params                      VideoWorkbenchParams `json:"params"`
	MinDuration                 int                  `json:"minDuration"`
	MaxDuration                 int                  `json:"maxDuration"`
	AspectRatios                []string             `json:"aspectRatios"`
	Resolutions                 []string             `json:"resolutions"`
	MaxReferenceImages          int                  `json:"maxReferenceImages"`
	MaxReferenceAudios          int                  `json:"maxReferenceAudios"`
	MaxReferenceVideos          int                  `json:"maxReferenceVideos"`
	AudioReferenceRequiresImage bool                 `json:"audioReferenceRequiresImage"`
	SupportsFirstFrame          bool                 `json:"supportsFirstFrame"`
	SupportsAudioOutput         bool                 `json:"supportsAudioOutput"`
	SupportsReturnLastFrame     bool                 `json:"supportsReturnLastFrame"`
	SupportsCancel              bool                 `json:"supportsCancel"`
}

var workbenchDefaultParams = VideoWorkbenchParams{Duration: 5, AspectRatio: "16:9", Resolution: "720p"}

// The workbench product caps reference audio/video at three clips each,
// independent of what the exact model accepts. Images have no product cap and
// follow the model limit.
const (
	videoWorkbenchReferenceAudioCap = 3
	videoWorkbenchReferenceVideoCap = 3
)

func workbenchModels(rows []KeyModelRow) []videoWorkbenchModel {
	models := make([]videoWorkbenchModel, 0)
	for _, row := range rows {
		if row.Kind != KindVideo || row.ProviderCode != "volcengine" {
			continue
		}
		if model, supported := workbenchModelCapability(row.ModelID); supported {
			models = append(models, model)
		}
	}
	return models
}

func workbenchModelCapability(modelID string) (videoWorkbenchModel, bool) {
	if !WorkbenchVideoModelAllowed(modelID) {
		return videoWorkbenchModel{}, false
	}
	maxDuration := 15
	if modelID == "doubao-seedance-2-5-260628" {
		maxDuration = 30
	}
	resolutions := []string{"480p", "720p"}
	if modelID != "doubao-seedance-2-0-mini-260615" {
		resolutions = append(resolutions, "1080p")
	}
	return videoWorkbenchModel{
		ModelID:                     modelID,
		ProviderCode:                "volcengine",
		Params:                      workbenchDefaultParams,
		MinDuration:                 4,
		MaxDuration:                 maxDuration,
		AspectRatios:                []string{"16:9", "9:16", "1:1", "4:3", "3:4", "21:9", "adaptive"},
		Resolutions:                 resolutions,
		MaxReferenceImages:          gatewaymedia.SeedanceReferenceImageLimit(modelID),
		MaxReferenceAudios:          min(gatewaymedia.SeedanceReferenceAudioLimit(modelID), videoWorkbenchReferenceAudioCap),
		MaxReferenceVideos:          min(gatewaymedia.SeedanceReferenceVideoLimit(modelID), videoWorkbenchReferenceVideoCap),
		AudioReferenceRequiresImage: gatewaymedia.SeedanceAudioReferenceRequiresImage(modelID),
		SupportsFirstFrame:          gatewaymedia.SeedanceSupportsFirstLastFrame(modelID),
		SupportsAudioOutput:         gatewaymedia.SeedanceSupportsAudioOutput(modelID),
		SupportsReturnLastFrame:     gatewaymedia.SeedanceSupportsReturnLastFrame(modelID),
		SupportsCancel:              true,
	}, true
}

type videoWorkbenchGenerationDTO struct {
	GenerationID     string              `json:"generationId"`
	SetID            string              `json:"setId"`
	ShotID           string              `json:"shotId"`
	AttemptNo        int                 `json:"attemptNo"`
	Status           string              `json:"status"`
	TrackingState    string              `json:"trackingState,omitempty"`
	Message          string              `json:"message,omitempty"`
	CreatedAt        int64               `json:"createdAt"`
	Inputs           VideoWorkbenchInput `json:"inputs"`
	LastFrameURL     string              `json:"lastFrameUrl,omitempty"`
	TailFramePending bool                `json:"tailFramePending,omitempty"`
	Expired          bool                `json:"expired"`
	Archived         bool                `json:"archived"`
	SupportsCancel   bool                `json:"supportsCancel"`
}

func workbenchGenerationDTO(g VideoWorkbenchGeneration) videoWorkbenchGenerationDTO {
	return videoWorkbenchGenerationDTO{
		GenerationID: g.ID, SetID: g.SetID, ShotID: g.ShotID, AttemptNo: g.AttemptNo,
		Status: g.Status, TrackingState: g.TrackingState, Message: g.ErrorMessage, CreatedAt: g.CreatedAt, Inputs: g.Input,
		SupportsCancel: g.Status == "queued" && WorkbenchVideoModelAllowed(g.Input.ModelID) && videosJobIDPattern.MatchString(g.MediaJobID),
		Expired:        g.Status == "completed" && g.TrackingState == "content_expired",
	}
}

func (rt *playgroundRoutes) workbenchGenerationWithContent(ctx context.Context, viewer string, g VideoWorkbenchGeneration) (videoWorkbenchGenerationDTO, error) {
	dto := workbenchGenerationDTO(g)
	if g.Status != "completed" {
		return dto, nil
	}
	archived, err := rt.deps.VideoWorkbench.hasVideoWorkbenchArtifact(ctx, viewer, g.ID)
	if err != nil {
		return dto, err
	}
	dto.Archived = archived
	if archived {
		dto.Expired = false
	}
	model, _ := workbenchModelCapability(g.Input.ModelID)
	if (g.Input.Params.ReturnLastFrame || model.SupportsFirstFrame) && rt.hasWorkbenchTail(ctx, viewer, g.ID) {
		dto.LastFrameURL = "/playground/videos/generations/" + g.ID + "/last-frame"
	}
	dto.TailFramePending = model.SupportsFirstFrame && dto.LastFrameURL == ""
	return dto, nil
}

func writeWorkbenchStoreError(w http.ResponseWriter, err error) {
	result := &HTTPError{Status: 500, Code: "playground_video_store_failed", Message: "视频工作台读写失败"}
	switch {
	case errors.Is(err, ErrVideoWorkbenchTargetDeleted):
		result = &HTTPError{Status: 410, Code: "playground_idempotency_target_deleted", Message: "原请求所属的分镜或视频集已删除"}
	case errors.Is(err, ErrVideoWorkbenchNotFound):
		result = &HTTPError{Status: 404, Code: "playground_video_not_found", Message: "视频集、分镜或生成版本不存在"}
	case errors.Is(err, ErrVideoWorkbenchIdempotencyConflict):
		result = &HTTPError{Status: 409, Code: "playground_idempotency_conflict", Message: "该请求编号已用于不同的生成输入"}
	case errors.Is(err, ErrVideoWorkbenchStoreUnavailable):
		result = &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "视频工作台存储暂不可用"}
	case errors.Is(err, ErrVideoWorkbenchInUse):
		result = &HTTPError{Status: 409, Code: "playground_video_in_use", Message: "仍有任务在处理，请处理后再试"}
	case errors.Is(err, ErrVideoWorkbenchTransitionInvalid):
		result = &HTTPError{Status: 409, Code: "playground_video_state_changed", Message: "任务状态已变化，请刷新"}
	case errors.Is(err, ErrVideoWorkbenchSetIncomplete):
		result = &HTTPError{Status: 409, Code: "playground_set_incomplete", Message: "请先补齐视频集名称、描述、剧本和 API Key"}
	case errors.Is(err, ErrVideoWorkbenchAdaptiveSet):
		result = &HTTPError{Status: 409, Code: "playground_set_incomplete", Message: "请先在视频集设置中选择固定画幅"}
	case errors.Is(err, ErrVideoWorkbenchPreviousIncomplete):
		result = &HTTPError{Status: 409, Code: "playground_previous_shot_incomplete", Message: "请先生成上一镜当前选定的版本"}
	case errors.Is(err, ErrVideoWorkbenchPreviousChanged):
		result = &HTTPError{Status: 409, Code: "playground_previous_shot_changed", Message: "上一镜的选定版本已变化，请刷新后确认生成"}
	case errors.Is(err, ErrVideoWorkbenchContinuityConflict):
		result = &HTTPError{Status: 409, Code: "playground_continuity_conflict", Message: "本镜设置与上一镜尾帧续接冲突，请调整参考素材、开场方式或视频型号"}
	case errors.Is(err, ErrVideoWorkbenchSetChanged):
		result = &HTTPError{Status: 409, Code: "playground_set_changed", Message: "视频集的 API Key 已改变，请刷新后重试"}
	}
	writeHTTPError(w, result)
}

func (rt *playgroundRoutes) videoWorkbenchProviderParts(ctx context.Context, viewer, setID string, ids []string) ([]map[string]string, *HTTPError) {
	if len(ids) == 0 {
		return nil, nil
	}
	if setID == "" {
		return nil, invalidRequest("请先创建视频集，再选择该集的参考图")
	}
	if rt.deps.VideoAssets == nil {
		return nil, &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "素材存储暂不可用"}
	}
	images, err := rt.deps.VideoAssets.ReadVideoWorkbenchImages(ctx, viewer, setID, ids)
	if err != nil {
		return nil, videoWorkbenchAssetError(err)
	}
	parts := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		image, ok := images[id]
		if !ok {
			return nil, &HTTPError{Status: 404, Code: "playground_asset_not_found", Message: "本次选择的参考图已不可用"}
		}
		parts = append(parts, map[string]string{"role": "reference_image", "url": workbenchDataURL(image.MIME, image.Data)})
	}
	return parts, nil
}

func (rt *playgroundRoutes) videoWorkbenchAudioParts(ctx context.Context, viewer, setID string, model videoWorkbenchModel, ids []string) ([]map[string]string, *HTTPError) {
	if len(ids) == 0 {
		return nil, nil
	}
	if setID == "" {
		return nil, invalidRequest("请先创建视频集，再选择该集的参考音频")
	}
	if rt.deps.VideoAssets == nil {
		return nil, &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "素材存储暂不可用"}
	}
	audios, err := rt.deps.VideoAssets.ReadVideoWorkbenchAudio(ctx, viewer, setID, ids)
	if err != nil {
		return nil, videoWorkbenchAssetError(err)
	}
	limit := workbenchReferenceAudioLimit(model)
	total := int64(0)
	parts := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		audio, ok := audios[id]
		if !ok {
			return nil, &HTTPError{Status: 404, Code: "playground_asset_not_found", Message: "本次选择的参考音频已不可用"}
		}
		total += audio.DurationMS
		if audio.DurationMS < 2000 || total > limit {
			return nil, invalidRequest(fmt.Sprintf("每段参考音频至少 2 秒，总时长最多 %d 秒", limit/1000))
		}
		parts = append(parts, map[string]string{"role": "reference_audio", "url": workbenchDataURL(audio.MIME, audio.Data)})
	}
	return parts, nil
}

func workbenchReferenceAudioLimit(model videoWorkbenchModel) int64 {
	if model.AudioReferenceRequiresImage {
		return 15_000
	}
	return 30_000
}

func workbenchDataURL(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func (rt *playgroundRoutes) videoWorkbenchViewer(w http.ResponseWriter, r *http.Request) (Scope, bool) {
	scope, err := rt.deps.ScopeResolver(r)
	if err != nil || strings.TrimSpace(scope.ViewerID) == "" {
		writeHTTPError(w, unauthorizedError(err))
		return Scope{}, false
	}
	if rt.deps.VideoWorkbench == nil {
		writeHTTPError(w, &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "视频工作台暂不可用"})
		return Scope{}, false
	}
	return scope, true
}

func (rt *playgroundRoutes) videoWorkbenchModels(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	rows, httpErr := rt.resolveKeyModelRows(r.Context(), scope.ViewerID, strings.TrimSpace(r.URL.Query().Get("apiKeyId")))
	if httpErr != nil {
		writeHTTPError(w, httpErr)
		return
	}
	writeOKPayload(w, map[string]any{"models": workbenchModels(rows)})
}

func (rt *playgroundRoutes) videoWorkbenchList(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	sets, err := rt.deps.VideoWorkbench.ListSets(r.Context(), scope.ViewerID)
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	items := make([]map[string]any, 0, len(sets))
	for _, set := range sets {
		items = append(items, map[string]any{"setId": set.ID, "name": set.Name, "brief": set.Brief, "apiKeyId": set.APIKeyID, "updatedAt": set.UpdatedAt, "shotCount": set.ShotCount})
	}
	writeOKPayload(w, map[string]any{"sets": items})
}

func (rt *playgroundRoutes) videoWorkbenchDetail(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	set, err := rt.deps.VideoWorkbench.GetSet(r.Context(), scope.ViewerID, r.PathValue("id"))
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	shots := make([]map[string]any, 0, len(set.Shots))
	for _, shot := range set.Shots {
		generations := make([]videoWorkbenchGenerationDTO, 0, len(shot.Generations))
		for _, item := range shot.Generations {
			dto, err := rt.workbenchGenerationWithContent(r.Context(), scope.ViewerID, item)
			if err != nil {
				writeWorkbenchStoreError(w, err)
				return
			}
			generations = append(generations, dto)
		}
		draft := applyVideoWorkbenchSetFormat(shot.Input, set.GenerationSettings)
		shots = append(shots, map[string]any{"shotId": shot.ID, "sortIndex": shot.SortIndex, "title": shot.Title, "scriptExcerpt": shot.ScriptExcerpt, "draftInput": draft, "latestGenerationId": shot.LatestGenerationID, "preferredGenerationId": shot.PreferredGenerationID, "generations": generations})
	}
	writeOKPayload(w, map[string]any{"setId": set.ID, "name": set.Name, "brief": set.Brief, "script": set.Script, "apiKeyId": set.APIKeyID, "generationSettings": set.GenerationSettings, "updatedAt": set.UpdatedAt, "shots": shots})
}

func (rt *playgroundRoutes) videoWorkbenchInputSnapshot(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	g, err := rt.deps.VideoWorkbench.GetGeneration(r.Context(), scope.ViewerID, r.PathValue("id"))
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	writeOKPayload(w, workbenchGenerationDTO(g))
}

func (rt *playgroundRoutes) videoWorkbenchCreateSet(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	body, err := readJSONBody(r, 256<<10)
	var req struct {
		Name               string                            `json:"name"`
		Brief              string                            `json:"brief"`
		Script             string                            `json:"script"`
		APIKeyID           string                            `json:"apiKeyId"`
		GenerationSettings *VideoWorkbenchGenerationSettings `json:"generationSettings"`
	}
	if err != nil || decodeWorkbenchManagementRequest(body, &req) != nil || !validVideoWorkbenchSetFields(req.Name, req.Brief, req.Script, req.APIKeyID) {
		writeHTTPError(w, invalidRequest("请填写视频集名称、描述、剧本并选择 API Key"))
		return
	}
	rows, httpErr := rt.resolveKeyModelRows(r.Context(), scope.ViewerID, req.APIKeyID)
	if httpErr != nil {
		writeHTTPError(w, httpErr)
		return
	}
	if req.GenerationSettings != nil && !validateVideoWorkbenchGenerationSettings(rows, req.GenerationSettings) {
		writeHTTPError(w, invalidRequest("视频集生成设置与 API Key 或模型能力不兼容"))
		return
	}
	set, err := rt.deps.VideoWorkbench.CreateSet(r.Context(), scope.ViewerID, req.Name, req.Brief, req.Script, req.APIKeyID, req.GenerationSettings)
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	writeOKPayload(w, map[string]any{"setId": set.ID, "name": set.Name, "brief": set.Brief, "script": set.Script, "apiKeyId": set.APIKeyID, "generationSettings": set.GenerationSettings, "updatedAt": set.UpdatedAt, "shots": []any{}})
}

func (rt *playgroundRoutes) videoWorkbenchCreate(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	body, err := readJSONBody(r, 128<<10)
	if err != nil {
		writeHTTPError(w, invalidRequest("无法读取视频生成请求"))
		return
	}
	var req videoWorkbenchCreateRequest
	if decodeWorkbenchRequest(body, &req) != nil || !workbenchRequestID.MatchString(req.RequestID) {
		writeHTTPError(w, invalidRequest("生成请求或 requestId 无效"))
		return
	}
	req.RequestID = strings.ToLower(req.RequestID)
	shotID := r.PathValue("id")
	if shotID != "" && req.SetID != "" {
		writeHTTPError(w, invalidRequest("重做时由分镜路径确定视频集"))
		return
	}
	if req.VersionID != "" && (shotID == "" || !sanitizeArtifactID(req.VersionID)) {
		writeHTTPError(w, invalidRequest("请指定当前分镜的待生成版本"))
		return
	}

	// Hash the original intent, not defaults or refreshed permissions.
	intent, _ := json.Marshal(struct {
		ShotID  string
		Request videoWorkbenchCreateRequest
	}{ShotID: shotID, Request: req})
	digest := sha256.Sum256(intent)
	hash := hex.EncodeToString(digest[:])
	store := rt.deps.VideoWorkbench
	if prior, exists, err := store.LookupAttempt(r.Context(), scope.ViewerID, req.RequestID, hash); err != nil {
		writeWorkbenchStoreError(w, err)
		return
	} else if exists {
		prior, err = rt.recoverWorkbenchSubmission(r.Context(), scope.ViewerID, prior)
		if err != nil {
			writeWorkbenchStoreError(w, err)
			return
		}
		writeOKPayload(w, workbenchGenerationDTO(prior))
		return
	}
	if shotID != "" {
		req.SetID, err = store.GetShotSetID(r.Context(), scope.ViewerID, shotID)
		if err != nil {
			writeWorkbenchStoreError(w, err)
			return
		}
	}
	if req.VersionID != "" {
		version, err := store.GetGeneration(r.Context(), scope.ViewerID, req.VersionID)
		if err != nil {
			writeWorkbenchStoreError(w, err)
			return
		}
		if version.ShotID != shotID || version.SetID != req.SetID {
			writeWorkbenchStoreError(w, ErrVideoWorkbenchNotFound)
			return
		}
		if version.Status != "pending" {
			// A concurrent copy of this request may have reserved the version
			// since the initial lookup. Preserve the original request's receipt.
			if prior, exists, lookupErr := store.LookupAttempt(r.Context(), scope.ViewerID, req.RequestID, hash); lookupErr != nil {
				writeWorkbenchStoreError(w, lookupErr)
				return
			} else if exists {
				writeOKPayload(w, workbenchGenerationDTO(prior))
				return
			}
			writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_version_already_started", Message: "该版本已开始过生成，请保存为新版本"})
			return
		}
		req.VideoWorkbenchInput = version.Input
	}
	if req.SetID == "" {
		writeWorkbenchStoreError(w, ErrVideoWorkbenchSetIncomplete)
		return
	}
	set, err := store.GetSet(r.Context(), scope.ViewerID, req.SetID)
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if !validVideoWorkbenchSetFields(set.Name, set.Brief, set.Script, set.APIKeyID) {
		writeWorkbenchStoreError(w, ErrVideoWorkbenchSetIncomplete)
		return
	}
	if err := validateVideoWorkbenchSetFormat(set.GenerationSettings); err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if set.GenerationSettings != nil && shotID != "" && req.VersionID == "" {
		writeHTTPError(w, invalidRequest("请指定待生成版本。已有成片可另存新版本"))
		return
	}
	req.APIKeyID = set.APIKeyID
	if req.ReplayFromGenerationID != "" {
		source, err := store.GetGeneration(r.Context(), scope.ViewerID, req.ReplayFromGenerationID)
		if err != nil {
			writeWorkbenchStoreError(w, err)
			return
		}
		if shotID == "" || source.ShotID != shotID || source.SetID != req.SetID {
			writeWorkbenchStoreError(w, ErrVideoWorkbenchNotFound)
			return
		}
	}
	// Prompt-bound references are the single source of truth: legacy reference
	// lists are appended as asset parts, then the compiler assigns
	// @ImageN/@AudioN/@VideoN tokens per family and derives the typed lists.
	req.PromptParts = appendLegacyWorkbenchReferences(req.PromptParts, req.Inputs.ReferenceAssetIDs, req.Inputs.ReferenceAudioAssetIDs, req.Inputs.ReferenceVideoURLs)
	references := map[string]videoWorkbenchAssetReference{}
	if ids := workbenchPromptAssetIDs(req.PromptParts); len(ids) > 0 {
		references, err = rt.deps.VideoAssets.ReadVideoWorkbenchAssetReferences(r.Context(), scope.ViewerID, req.SetID, ids)
		if err != nil {
			if errors.Is(err, errVideoWorkbenchAssetNotFound) {
				writeHTTPError(w, invalidRequest("提示词引用的素材不在本视频集素材库中"))
			} else {
				writeWorkbenchStoreError(w, err)
			}
			return
		}
	}
	prompt, httpErr := compileWorkbenchPrompt(req.PromptParts, references)
	if httpErr != nil {
		writeHTTPError(w, httpErr)
		return
	}
	req.Inputs.ReferenceAssetIDs = prompt.ImageIDs
	req.Inputs.ReferenceAudioAssetIDs = prompt.AudioIDs
	req.Inputs.ReferenceVideoAssetIDs = prompt.VideoIDs
	req.Inputs.ReferenceVideoURLs = prompt.VideoURLs
	rows, httpErr := rt.resolveKeyModelRows(r.Context(), scope.ViewerID, req.APIKeyID)
	if httpErr != nil {
		writeHTTPError(w, httpErr)
		return
	}
	var capability *videoWorkbenchModel
	for _, item := range workbenchModels(rows) {
		if item.ModelID == req.ModelID {
			capability = &item
			break
		}
	}
	if capability == nil {
		writeHTTPError(w, modelNotAvailable("该型号未对所选 Key 的视频工作台开放"))
		return
	}
	if req.Params == (VideoWorkbenchParams{}) {
		req.Params = capability.Params
		if req.Inputs.FirstFrame != nil && req.ModelID == "doubao-seedance-2-5-260628" {
			req.Params.AspectRatio = "adaptive"
		}
	}
	req.VideoWorkbenchInput = applyVideoWorkbenchSetFormat(req.VideoWorkbenchInput, set.GenerationSettings)
	req.Params.ReturnLastFrame = capability.SupportsFirstFrame && capability.SupportsReturnLastFrame
	if !validWorkbenchParams(req.Params, *capability) || !validWorkbenchMedia(req.Inputs, *capability) {
		writeHTTPError(w, &HTTPError{Status: 400, Code: "playground_model_capability_conflict", Message: "所选型号和输入组合不可用"})
		return
	}
	if req.Inputs.FirstFrame != nil && req.ModelID == "doubao-seedance-2-5-260628" && req.Params.AspectRatio != "adaptive" {
		if set.GenerationSettings != nil {
			writeHTTPError(w, invalidRequest("Seedance 2.5 的指定首帧要求自适应画幅，与视频集固定画幅不兼容；请选择其他型号或移除首帧"))
		} else {
			writeHTTPError(w, invalidRequest("Seedance 2.5 使用指定首帧时，请将画幅设为自适应"))
		}
		return
	}
	if set.GenerationSettings != nil && capability.SupportsFirstFrame {
		previous, err := previousWorkbenchShot(r.Context(), store.db, scope.ViewerID, req.SetID, shotID)
		if err != nil {
			writeWorkbenchStoreError(w, err)
			return
		}
		if req.ExpectedPreviousGenerationID != "" && req.ExpectedPreviousGenerationID != previous.generationID {
			writeWorkbenchStoreError(w, ErrVideoWorkbenchPreviousChanged)
			return
		}
		if previous.number > 0 {
			if previous.status != "completed" {
				writeWorkbenchStoreError(w, ErrVideoWorkbenchPreviousIncomplete)
				return
			}
			if !usesAutomaticWorkbenchFirstFrame(req.VideoWorkbenchInput, *capability) {
				writeWorkbenchStoreError(w, ErrVideoWorkbenchContinuityConflict)
				return
			}
			if frame := req.Inputs.FirstFrame; frame != nil && frame.SourceGenerationID != previous.generationID {
				writeWorkbenchStoreError(w, ErrVideoWorkbenchPreviousChanged)
				return
			}
			req.Inputs.FirstFrame = &VideoWorkbenchFirstFrame{Source: "generation_last_frame", SourceGenerationID: previous.generationID}
		}
	}
	parts, httpErr := rt.videoWorkbenchProviderParts(r.Context(), scope.ViewerID, req.SetID, req.Inputs.ReferenceAssetIDs)
	if httpErr != nil {
		writeHTTPError(w, httpErr)
		return
	}
	audioParts, httpErr := rt.videoWorkbenchAudioParts(r.Context(), scope.ViewerID, req.SetID, *capability, req.Inputs.ReferenceAudioAssetIDs)
	if httpErr != nil {
		writeHTTPError(w, httpErr)
		return
	}
	videoParts := make([]map[string]string, 0, len(req.Inputs.ReferenceVideoURLs))
	for _, url := range req.Inputs.ReferenceVideoURLs {
		videoParts = append(videoParts, map[string]string{"role": "reference_video", "url": url})
	}
	payload := map[string]any{"model": req.ModelID, "prompt": prompt, "seconds": req.Params.Duration}
	if req.Params.AspectRatio == "adaptive" {
		payload["resolution"] = req.Params.Resolution
	} else {
		payload["size"] = workbenchVideoSize(req.Params)
	}
	if len(parts) > 0 {
		payload["input_mode"] = "reference"
		payload["input_images"] = parts
	}
	if len(audioParts) > 0 {
		payload["input_mode"] = "reference"
		payload["input_audios"] = audioParts
	}
	if len(videoParts) > 0 {
		payload["input_mode"] = "reference"
		payload["input_videos"] = videoParts
	}
	var inputTail decodedImage
	if frame := req.Inputs.FirstFrame; frame != nil {
		if frame.Source == "asset" {
			frameParts, frameErr := rt.videoWorkbenchProviderParts(r.Context(), scope.ViewerID, req.SetID, []string{frame.AssetID})
			if frameErr != nil {
				writeHTTPError(w, frameErr)
				return
			}
			payload["input_images"] = []map[string]string{{"role": "first_frame", "url": frameParts[0]["url"]}}
		} else {
			inputTail, err = rt.readWorkbenchTail(r.Context(), scope.ViewerID, req.SetID, frame.SourceGenerationID)
			if err != nil {
				if !errors.Is(err, ErrVideoWorkbenchNotFound) {
					writeWorkbenchStoreError(w, err)
				} else if set.GenerationSettings != nil && usesAutomaticWorkbenchFirstFrame(req.VideoWorkbenchInput, *capability) {
					writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_previous_shot_tail_pending", Message: "上一镜尾帧待补充，请先在上一镜成片卡补传尾帧"})
				} else {
					writeHTTPError(w, &HTTPError{Status: 404, Code: "playground_last_frame_unavailable", Message: "该版本的尾帧不可用，请重新选首帧"})
				}
				return
			}
			payload["input_images"] = []map[string]string{{"role": "first_frame", "url": workbenchDataURL(inputTail.MIME, inputTail.Data)}}
		}
		payload["input_mode"] = "first_frame"
	}
	if req.Params.Audio != nil {
		payload["audio"] = *req.Params.Audio
	}
	if req.Params.ReturnLastFrame {
		payload["return_last_frame"] = true
	}
	encoded, err := json.Marshal(payload)
	if err != nil || len(encoded) > 15<<20 {
		writeHTTPError(w, &HTTPError{Status: 413, Code: "playground_payload_too_large", Message: "请减少本次参与生成的参考图或缩小图片"})
		return
	}
	generation, created, err := store.createAttempt(r.Context(), scope.ViewerID, req.SetID, shotID, req.RequestID, hash, req.VideoWorkbenchInput, inputTail, req.VersionID, set.GenerationSettings)
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if !created {
		writeOKPayload(w, workbenchGenerationDTO(generation))
		return
	}
	// Once the attempt is recorded, browser disconnects must not interrupt
	// saving the upstream receipt. A timed-out create is never replayed here.
	dispatchCtx, cancel := context.WithTimeout(WithWorkbenchVideoCreate(context.WithoutCancel(r.Context())), 90*time.Second)
	status, jobID, note := rt.dispatchWorkbenchCreate(dispatchCtx, scope, req.APIKeyID, encoded)
	cancel()
	saveCtx, release := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer release()
	generationID := generation.ID
	generation, err = store.UpdateGeneration(saveCtx, scope.ViewerID, generationID, "submitting", status, jobID, note)
	if errors.Is(err, ErrVideoWorkbenchTransitionInvalid) {
		generation, err = store.GetGeneration(saveCtx, scope.ViewerID, generationID)
	}
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	writeOKPayload(w, workbenchGenerationDTO(generation))
}

func usesAutomaticWorkbenchFirstFrame(input VideoWorkbenchInput, model videoWorkbenchModel) bool {
	return model.SupportsFirstFrame && !input.Inputs.IndependentOpening &&
		(model.ModelID != "doubao-seedance-2-5-260628" || input.Params.AspectRatio == "adaptive") &&
		len(input.Inputs.ReferenceAssetIDs) == 0 && len(input.Inputs.ReferenceAudioAssetIDs) == 0 &&
		len(input.Inputs.ReferenceVideoURLs) == 0 &&
		(input.Inputs.FirstFrame == nil || input.Inputs.FirstFrame.Source == "generation_last_frame")
}

func validWorkbenchParams(params VideoWorkbenchParams, model videoWorkbenchModel) bool {
	if params.Audio != nil && !model.SupportsAudioOutput {
		return false
	}
	if params.ReturnLastFrame && !model.SupportsReturnLastFrame {
		return false
	}
	return params.Duration >= model.MinDuration && params.Duration <= model.MaxDuration &&
		slices.Contains(model.AspectRatios, params.AspectRatio) && slices.Contains(model.Resolutions, params.Resolution)
}

// workbenchVideoSize encodes a validated fixed ratio and resolution tier for the
// gateway's WxH mapping. The provider determines the exact output dimensions.
func workbenchVideoSize(params VideoWorkbenchParams) string {
	var width, height, pixels int
	_, _ = fmt.Sscanf(params.AspectRatio, "%d:%d", &width, &height)
	_, _ = fmt.Sscanf(params.Resolution, "%dp", &pixels)
	short := min(width, height)
	scale := (pixels + short/2) / short
	return fmt.Sprintf("%dx%d", width*scale, height*scale)
}

func validWorkbenchMedia(media VideoWorkbenchMedia, model videoWorkbenchModel) bool {
	if len(media.ReferenceAssetIDs) > model.MaxReferenceImages ||
		len(media.ReferenceAudioAssetIDs) > model.MaxReferenceAudios ||
		len(media.ReferenceVideoAssetIDs) > model.MaxReferenceVideos ||
		len(media.ReferenceVideoURLs) > model.MaxReferenceVideos {
		return false
	}
	if model.AudioReferenceRequiresImage && len(media.ReferenceAudioAssetIDs) > 0 && len(media.ReferenceAssetIDs) == 0 && len(media.ReferenceVideoURLs) == 0 {
		return false
	}
	seen := make(map[string]bool)
	for _, ids := range [][]string{media.ReferenceAssetIDs, media.ReferenceAudioAssetIDs, media.ReferenceVideoAssetIDs} {
		for _, id := range ids {
			if !sanitizeArtifactID(id) || seen[id] {
				return false
			}
			seen[id] = true
		}
	}
	seenURLs := make(map[string]bool)
	for _, url := range media.ReferenceVideoURLs {
		if seenURLs[url] || gatewaymedia.ValidateArtifactURL(url) != nil {
			return false
		}
		seenURLs[url] = true
	}
	frame := media.FirstFrame
	if frame == nil {
		return true
	}
	if !model.SupportsFirstFrame || len(media.ReferenceAssetIDs) > 0 || len(media.ReferenceAudioAssetIDs) > 0 || len(media.ReferenceVideoURLs) > 0 {
		return false
	}
	switch frame.Source {
	case "asset":
		return sanitizeArtifactID(frame.AssetID) && !seen[frame.AssetID] && frame.SourceGenerationID == ""
	case "generation_last_frame":
		return sanitizeArtifactID(frame.SourceGenerationID) && frame.AssetID == ""
	default:
		return false
	}
}

func (rt *playgroundRoutes) dispatchWorkbenchCreate(ctx context.Context, scope Scope, keyID string, body []byte) (string, string, string) {
	res, err := rt.deps.Dispatch.Dispatch(ctx, DispatchRequest{
		APIKeyID: keyID, OwnerID: scope.ViewerID, RemoteAddr: scope.RemoteAddr,
		Path: workbenchVideoPath, Method: http.MethodPost,
		Headers: map[string]string{"accept": "application/json", "content-type": "application/json"},
		Body:    body,
	})
	if res == nil || err != nil {
		var httpErr *HTTPError
		if errors.As(err, &httpErr) && httpErr.Status >= 400 && httpErr.Status < 500 {
			return "failed", "", httpErr.Message
		}
		return "submission_unknown", "", "无法确认上游是否接单，请查询原尝试"
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, videoMetaMaxBytes))
	if err != nil {
		return "submission_unknown", "", "未能完整读取受理回执"
	}
	if res.Status < 200 || res.Status >= 300 {
		note := upstreamDispatchMessage("视频创建", res.Status, raw)
		switch res.Status {
		case 400, 401, 403, 404, 413, 422, 429:
			return "failed", "", note
		default:
			return "submission_unknown", "", note
		}
	}
	var result struct {
		TaskID string `json:"task_id"`
	}
	if json.Unmarshal(raw, &result) != nil || !videosJobIDPattern.MatchString(result.TaskID) {
		return "submission_unknown", "", "未收到可查询的任务编号"
	}
	return "queued", result.TaskID, ""
}

func (rt *playgroundRoutes) videoWorkbenchGeneration(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	store := rt.deps.VideoWorkbench
	g, err := store.GetGeneration(r.Context(), scope.ViewerID, r.PathValue("id"))
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	g, err = rt.recoverWorkbenchSubmission(r.Context(), scope.ViewerID, g)
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if r.Method == http.MethodPost {
		switch g.Status {
		case "submission_unknown":
			// 设计状态机（演练场视频集工作台设计：submission_unknown --用户确认放弃-->
			// abandoned；§4.6 要求提供明确放弃入口）：未知受理没有可等待取消确认的
			// 上游任务，序列集 409 门只拦存在上游任务的 queued/running；否则主流程的
			// 未知受理将永远没有出口。
			g, err = store.UpdateGeneration(r.Context(), scope.ViewerID, g.ID, g.Status, "abandoned", g.MediaJobID, "已停止本地跟踪，上游可能继续执行")
		case "queued", "running":
			if usesSequence, checkErr := store.usesWorkbenchSequence(r.Context(), g); checkErr != nil {
				writeWorkbenchStoreError(w, checkErr)
				return
			} else if usesSequence {
				writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_cancel_unconfirmed", Message: "上游任务尚未结束，仍需等待取消确认或生成结束"})
				return
			}
			g, err = store.UpdateGeneration(r.Context(), scope.ViewerID, g.ID, g.Status, "abandoned", g.MediaJobID, "已停止本地跟踪，上游可能继续执行")
		default:
			writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_generation_abandon_invalid", Message: "当前状态无法放弃跟踪"})
			return
		}
	} else if g.MediaJobID != "" && (g.Status == "queued" || g.Status == "running" || g.Status == "submission_unknown") {
		status, note, pollErr := rt.pollWorkbenchGeneration(r.Context(), scope, g.Input.APIKeyID, g.MediaJobID)
		if pollErr != nil {
			_ = store.setTracking(r.Context(), scope.ViewerID, g.ID, g.Status, "unavailable", pollErr.Message)
			writeHTTPError(w, pollErr)
			return
		}
		if g.TrackingState == "unavailable" {
			_ = store.setTracking(r.Context(), scope.ViewerID, g.ID, g.Status, "available", "")
			g.TrackingState = "available"
		}
		if status != g.Status && !(g.Status == "running" && status == "queued") {
			currentID := g.ID
			g, err = store.UpdateGeneration(r.Context(), scope.ViewerID, currentID, g.Status, status, g.MediaJobID, note)
			if errors.Is(err, ErrVideoWorkbenchTransitionInvalid) {
				g, err = store.GetGeneration(r.Context(), scope.ViewerID, currentID)
			}
		}
	}
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if g.Status == "completed" && g.Input.Params.ReturnLastFrame && !rt.hasWorkbenchTail(r.Context(), scope.ViewerID, g.ID) {
		cacheCtx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		_ = rt.cacheWorkbenchTail(cacheCtx, scope, g)
		cancel()
	}
	if g.Status == "completed" {
		_ = rt.cacheWorkbenchVideo(r.Context(), scope, g)
	}
	dto, err := rt.workbenchGenerationWithContent(r.Context(), scope.ViewerID, g)
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	writeOKPayload(w, dto)
}

func (rt *playgroundRoutes) videoWorkbenchCancel(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	store := rt.deps.VideoWorkbench
	g, err := store.GetGeneration(r.Context(), scope.ViewerID, r.PathValue("id"))
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if g.Status != "queued" || !WorkbenchVideoModelAllowed(g.Input.ModelID) || !videosJobIDPattern.MatchString(g.MediaJobID) {
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_cancel_unavailable", Message: "当前版本无法确认上游取消，请更新状态"})
		return
	}
	if cancelErr := rt.confirmWorkbenchCancel(r.Context(), scope, g); cancelErr != nil {
		writeHTTPError(w, cancelErr)
		return
	}
	id := g.ID
	g, err = store.UpdateGeneration(r.Context(), scope.ViewerID, id, g.Status, "cancelled", g.MediaJobID, "")
	if errors.Is(err, ErrVideoWorkbenchTransitionInvalid) {
		g, err = store.GetGeneration(r.Context(), scope.ViewerID, id)
	}
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	writeOKPayload(w, workbenchGenerationDTO(g))
}

func (rt *playgroundRoutes) confirmWorkbenchCancel(ctx context.Context, scope Scope, g VideoWorkbenchGeneration) *HTTPError {
	if rt.deps.Dispatch == nil {
		return dispatchFailed("视频取消暂不可用")
	}
	res, err := rt.deps.Dispatch.Dispatch(WithWorkbenchVideoCreate(ctx), DispatchRequest{
		APIKeyID: g.Input.APIKeyID, OwnerID: scope.ViewerID, RemoteAddr: scope.RemoteAddr,
		Path: workbenchVideoPath + "/" + g.MediaJobID, Method: http.MethodDelete,
	})
	if err != nil {
		return dispatchError("无法确认上游取消", err)
	}
	if res == nil || res.Body == nil {
		return dispatchFailed("未收到上游取消回执")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, videoMetaMaxBytes))
	if err == nil && res.Status == http.StatusUnauthorized {
		return workbenchMediaHTTPError("视频取消", res.Status, raw)
	}
	var confirmed struct {
		Status            string `json:"status"`
		ProviderConfirmed bool   `json:"provider_confirmed"`
	}
	if err != nil || res.Status != http.StatusOK || json.Unmarshal(raw, &confirmed) != nil || !confirmed.ProviderConfirmed || confirmed.Status != "cancelled" {
		return &HTTPError{Status: 409, Code: "playground_cancel_unconfirmed", Message: "未能确认上游已取消，任务可能仍在运行"}
	}
	return nil
}

func (rt *playgroundRoutes) videoWorkbenchStop(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	store := rt.deps.VideoWorkbench
	id := r.PathValue("id")
	ctx, release := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Second)
	defer release()
	confirmed := false
	for range 4 {
		g, err := store.GetGeneration(ctx, scope.ViewerID, id)
		if err != nil {
			writeWorkbenchStoreError(w, err)
			return
		}
		switch g.Status {
		case "cancelled", "abandoned", "completed", "failed":
			writeOKPayload(w, workbenchGenerationDTO(g))
			return
		case "submitting", "submission_unknown", "queued", "running":
		default:
			writeWorkbenchStoreError(w, ErrVideoWorkbenchTransitionInvalid)
			return
		}
		next, note := "abandoned", "已停止本地跟踪，上游可能继续执行"
		if g.Status == "queued" && !confirmed && WorkbenchVideoModelAllowed(g.Input.ModelID) && videosJobIDPattern.MatchString(g.MediaJobID) {
			cancelCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			confirmed = rt.confirmWorkbenchCancel(cancelCtx, scope, g) == nil
			cancel()
		}
		if confirmed && (g.Status == "queued" || g.Status == "running") {
			next, note = "cancelled", ""
		} else if usesSequence, checkErr := store.usesWorkbenchSequence(ctx, g); checkErr != nil {
			writeWorkbenchStoreError(w, checkErr)
			return
		} else if usesSequence {
			writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_cancel_unconfirmed", Message: "上游任务尚未结束，仍需等待取消确认或生成结束"})
			return
		}
		stopped, err := store.UpdateGeneration(ctx, scope.ViewerID, id, g.Status, next, g.MediaJobID, note)
		if errors.Is(err, ErrVideoWorkbenchTransitionInvalid) {
			continue
		}
		if err != nil {
			writeWorkbenchStoreError(w, err)
			return
		}
		writeOKPayload(w, workbenchGenerationDTO(stopped))
		return
	}
	writeWorkbenchStoreError(w, ErrVideoWorkbenchTransitionInvalid)
}

func (rt *playgroundRoutes) recoverWorkbenchSubmission(ctx context.Context, viewer string, g VideoWorkbenchGeneration) (VideoWorkbenchGeneration, error) {
	if g.Status != "submitting" || time.Since(time.UnixMilli(g.UpdatedAt)) < 2*time.Minute {
		return g, nil
	}
	store := rt.deps.VideoWorkbench
	current, err := store.UpdateGeneration(ctx, viewer, g.ID, "submitting", "submission_unknown", "", "提交回执未保存，无法确认上游是否接单")
	if errors.Is(err, ErrVideoWorkbenchTransitionInvalid) {
		return store.GetGeneration(ctx, viewer, g.ID)
	}
	return current, err
}

func (rt *playgroundRoutes) pollWorkbenchGeneration(ctx context.Context, scope Scope, key, jobID string) (string, string, *HTTPError) {
	res, err := rt.deps.Dispatch.Dispatch(ctx, DispatchRequest{
		APIKeyID: key, OwnerID: scope.ViewerID, RemoteAddr: scope.RemoteAddr,
		Path: workbenchVideoPath + "/" + jobID, Method: http.MethodGet,
	})
	if err != nil {
		return "", "", dispatchError("视频任务查询失败", err)
	}
	if res == nil {
		return "", "", dispatchFailed("视频任务查询未收到响应")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, videoMetaMaxBytes))
	if err != nil || res.Status < 200 || res.Status >= 300 {
		return "", "", workbenchMediaHTTPError("视频任务查询", res.Status, raw)
	}
	var result struct {
		Status string           `json:"status"`
		Error  *videosPollError `json:"error"`
	}
	if json.Unmarshal(raw, &result) == nil {
		note := ""
		if result.Error != nil {
			note = result.Error.Message
		}
		switch result.Status {
		case "queued", "completed", "failed":
			return result.Status, note, nil
		case "in_progress":
			return "running", note, nil
		case "cancelled":
			if result.Error != nil && result.Error.Code == "provider_cancelled" {
				return "cancelled", note, nil
			}
			return "", "", &HTTPError{Status: 409, Code: "playground_tracking_unavailable", Message: "本地任务已停止跟踪，未确认上游取消"}
		case "expired":
			return "", "", &HTTPError{Status: 409, Code: "playground_tracking_unavailable", Message: "上游任务已无法继续追踪，仍可查看原输入"}
		}
	}
	return "", "", dispatchFailed("无法识别视频任务状态，请稍后查询")
}

func workbenchMediaHTTPError(label string, status int, body []byte) *HTTPError {
	message := upstreamDispatchMessage(label, status, body)
	if status == http.StatusUnauthorized {
		var payload struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(body, &payload) == nil && (payload.Error.Code == "invalid_api_key" || upstreamErrorMessage(body) == "API Key 无效") {
			return KeyNotFound()
		}
		// The management session has already been authenticated. This 401 came from video dispatch.
		status = http.StatusBadGateway
	}
	if status < 400 || status > 599 {
		message = upstreamDispatchMessage(label, http.StatusBadGateway, body)
		status = http.StatusBadGateway
	}
	return &HTTPError{Status: status, Code: "playground_tracking_unavailable", Message: message}
}

func (rt *playgroundRoutes) videoWorkbenchContent(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	g, err := rt.deps.VideoWorkbench.GetGeneration(r.Context(), scope.ViewerID, r.PathValue("id"))
	if err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	if handled, archiveErr := rt.serveWorkbenchArchivedContent(w, r, scope, g); handled {
		return
	} else if archiveErr != nil {
		writeWorkbenchDeliveryError(w, archiveErr)
		return
	}
	if g.Status != "completed" || !videosJobIDPattern.MatchString(g.MediaJobID) {
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_video_not_ready", Message: "该版本暂无可取回的视频"})
		return
	}
	res, err := rt.deps.Dispatch.Dispatch(WithWorkbenchVideoCreate(r.Context()), DispatchRequest{
		APIKeyID: g.Input.APIKeyID, OwnerID: scope.ViewerID, RemoteAddr: scope.RemoteAddr,
		Path: workbenchVideoPath + "/" + g.MediaJobID + "/content", Method: http.MethodGet,
		Headers: map[string]string{"accept": "*/*"},
	})
	if err != nil {
		writeHTTPError(w, dispatchError("视频取回失败", err))
		return
	}
	if res == nil {
		writeHTTPError(w, dispatchFailed("视频取回未收到响应"))
		return
	}
	defer res.Body.Close()
	if res.Status != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, videoMetaMaxBytes))
		if res.Status == http.StatusGone && res.Header.Get("X-Juhe-Video-Content-State") == "upstream-expired" {
			_ = rt.deps.VideoWorkbench.setTracking(r.Context(), scope.ViewerID, g.ID, "completed", "content_expired", "视频内容已过期")
			writeHTTPError(w, &HTTPError{Status: 410, Code: "playground_artifact_expired", Message: "视频内容已过期，可按此版本重新生成"})
			return
		}
		writeHTTPError(w, workbenchMediaHTTPError("视频取回", res.Status, raw))
		return
	}
	typ := res.Header.Get("Content-Type")
	if typ == "" {
		typ = "application/octet-stream"
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Cache-Control", "no-store")
	if length := res.Header.Get("Content-Length"); length != "" {
		w.Header().Set("Content-Length", length)
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=shot-version-%d.mp4", g.AttemptNo))
	}
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, res.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
}
