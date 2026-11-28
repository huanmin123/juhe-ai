package playground

// 剧本拆镜工作台（演练场视频集工作台设计 §12）。本文件只负责拆镜的
// 请求、一次性文本派发、恢复和原子接受；视频派发永远不在这里发生。

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaymedia"
)

const videoWorkbenchStoryboardsTable = "juhe_business.playground_video_storyboards"

const (
	storyboardDispatchTimeout    = 90 * time.Second
	storyboardSaveTimeout        = 10 * time.Second
	storyboardRecoveryCushion    = 30 * time.Second
	storyboardInterruptedMessage = "拆镜请求已中断或结果未能保存，原请求不会再次派发；可手动发起新的拆镜请求"
)

var (
	ErrVideoWorkbenchStoryboardConflict = errors.New("video workbench storyboard idempotency conflict")
	ErrVideoWorkbenchStoryboardStale    = errors.New("video workbench storyboard snapshot is stale")
	ErrVideoWorkbenchStoryboardHasShots = errors.New("video workbench set has shots")
	ErrVideoWorkbenchStoryboardState    = errors.New("video workbench storyboard state is not acceptable")
	ErrVideoWorkbenchStoryboardInvalid  = errors.New("video workbench storyboard is invalid")
)

type storyboardContextKey struct{}

// IsWorkbenchStoryboard identifies the in-process text request to the gateway
// retry policy. A client cannot set this marker over HTTP.
func IsWorkbenchStoryboard(ctx context.Context) bool {
	marked, _ := ctx.Value(storyboardContextKey{}).(bool)
	return marked
}

// WithWorkbenchStoryboard marks a single in-process chat completion used for
// storyboard splitting. The gateway uses it to suppress sibling retries.
func WithWorkbenchStoryboard(ctx context.Context) context.Context {
	return context.WithValue(ctx, storyboardContextKey{}, true)
}

type storyboardRequest struct {
	RequestID           string                `json:"requestId"`
	TextModelID         string                `json:"textModelId"`
	VideoModelID        string                `json:"videoModelId"`
	VideoParams         *VideoWorkbenchParams `json:"videoParams"`
	DurationMin         int                   `json:"durationMin,omitempty"`
	DurationMax         int                   `json:"durationMax,omitempty"`
	TargetTotalDuration int                   `json:"targetTotalDuration,omitempty"`
}

type storyboardDurationPlan struct {
	Min                 int `json:"min"`
	Max                 int `json:"max"`
	TargetTotalDuration int `json:"targetTotalDuration,omitempty"`
}

func (settings VideoWorkbenchGenerationSettings) storyboardRequest(requestID string, defaultDuration int) storyboardRequest {
	return storyboardRequest{
		RequestID: requestID, TextModelID: settings.TextModelID, VideoModelID: settings.VideoModelID,
		VideoParams: &VideoWorkbenchParams{
			Duration: defaultDuration, AspectRatio: settings.AspectRatio, Resolution: settings.Resolution, Audio: settings.Audio,
		},
		DurationMin: settings.DurationMin, DurationMax: settings.DurationMax,
	}
}

type storyboardShot struct {
	Title         string              `json:"title"`
	ScriptExcerpt string              `json:"scriptExcerpt"`
	Input         VideoWorkbenchInput `json:"input"`
	MissingAssets []string            `json:"missingAssets,omitempty"`
}

type storyboardResponse struct {
	RequestID    string                  `json:"requestId"`
	Status       string                  `json:"status"`
	VideoModelID string                  `json:"videoModelId,omitempty"`
	VideoParams  *VideoWorkbenchParams   `json:"videoParams,omitempty"`
	DurationPlan *storyboardDurationPlan `json:"durationPlan,omitempty"`
	Shots        []storyboardShot        `json:"shots,omitempty"`
	Message      string                  `json:"message,omitempty"`
	ShotIDs      []string                `json:"shotIds,omitempty"`
}

type storyboardAcceptRequest struct {
	Shots []storyboardShot `json:"shots"`
}

type storyboardRow struct {
	ViewerID, SetID, RequestID, RequestHash string
	Status, ErrorMessage                    string
	ResultJSON                              []byte
	CreatedAt, UpdatedAt                    int64
}

type storyboardStoredResult struct {
	storyboardResponse
	Fingerprint string `json:"fingerprint"`
}

type storyboardAsset struct {
	ID, Category, Label, Description, Checksum, ExternalURL string
	DurationMS                                              int64
}

type storyboardSnapshot struct {
	SetID, Name, Brief, Script, APIKeyID string
	UpdatedAt                            int64
	GenerationSettings                   *VideoWorkbenchGenerationSettings
	Assets                               []storyboardAsset
	Shots                                []storyboardSnapshotShot
	Fingerprint                          string
}

type storyboardSnapshotShot struct {
	ID        string
	SortIndex int
	UpdatedAt int64
	Draft     json.RawMessage
}

func (rt *playgroundRoutes) videoWorkbenchStoryboardCreate(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	body, err := readJSONBody(r, 128<<10)
	if err != nil {
		writeHTTPError(w, invalidRequest("无法读取拆镜请求"))
		return
	}
	var req storyboardRequest
	if err := decodeStoryboardJSON(body, &req); err != nil {
		writeHTTPError(w, invalidRequest("拆镜请求无效"))
		return
	}
	req.RequestID = strings.TrimSpace(req.RequestID)
	req.TextModelID = strings.TrimSpace(req.TextModelID)
	req.VideoModelID = strings.TrimSpace(req.VideoModelID)
	if !workbenchRequestID.MatchString(req.RequestID) {
		writeHTTPError(w, invalidRequest("requestId 必填且格式有效"))
		return
	}
	setID := strings.TrimSpace(r.PathValue("id"))
	requestHash := storyboardIntentHash(req)
	prior, err := rt.deps.VideoWorkbench.getStoryboard(r.Context(), scope.ViewerID, setID, req.RequestID)
	if err == nil {
		if prior.RequestHash != requestHash {
			writeStoryboardStoreError(w, ErrVideoWorkbenchStoryboardConflict)
			return
		}
		rt.writeStoryboardRow(w, r, scope.ViewerID, prior)
		return
	}
	if !errors.Is(err, ErrVideoWorkbenchNotFound) {
		writeStoryboardStoreError(w, err)
		return
	}
	snapshot, err := rt.deps.VideoWorkbench.loadStoryboardSnapshot(r.Context(), scope.ViewerID, setID)
	if err != nil {
		writeStoryboardStoreError(w, err)
		return
	}
	if len(snapshot.Shots) > 0 {
		writeStoryboardStoreError(w, ErrVideoWorkbenchStoryboardHasShots)
		return
	}
	if !validVideoWorkbenchSetFields(snapshot.Name, snapshot.Brief, snapshot.Script, snapshot.APIKeyID) {
		writeWorkbenchStoreError(w, ErrVideoWorkbenchSetIncomplete)
		return
	}
	if err := validateVideoWorkbenchSetFormat(snapshot.GenerationSettings); err != nil {
		writeWorkbenchStoreError(w, err)
		return
	}
	usesSavedSettings := snapshot.GenerationSettings != nil
	if usesSavedSettings {
		if req.TextModelID != "" || req.VideoModelID != "" || req.VideoParams != nil || req.DurationMin != 0 || req.DurationMax != 0 || req.TargetTotalDuration != 0 {
			writeHTTPError(w, invalidRequest("拆镜使用视频集设置，请刷新后重试"))
			return
		}
		req = snapshot.GenerationSettings.storyboardRequest(req.RequestID, 0)
	} else if req.TextModelID == "" || req.VideoModelID == "" || req.VideoParams == nil {
		writeHTTPError(w, invalidRequest("请先在编辑视频集中保存生成设置"))
		return
	}
	if len(snapshot.Assets) == 0 {
		writeHTTPError(w, invalidRequest("请先保存集内素材"))
		return
	}
	if rt.deps.Dispatch == nil {
		writeHTTPError(w, &HTTPError{Status: 503, Code: codeEndpointDegraded, Message: "文本派发暂不可用"})
		return
	}
	rows, httpErr := rt.resolveKeyModelRows(r.Context(), scope.ViewerID, snapshot.APIKeyID)
	if httpErr != nil {
		writeHTTPError(w, httpErr)
		return
	}
	if !storyboardTextModelAvailable(rows, req.TextModelID) {
		writeHTTPError(w, modelNotAvailable("所选文本模型不支持 chat completions 结构化拆镜"))
		return
	}
	var capability *videoWorkbenchModel
	for _, model := range workbenchModels(rows) {
		if model.ModelID == req.VideoModelID {
			capability = &model
			break
		}
	}
	if capability == nil {
		writeHTTPError(w, modelNotAvailable("所选视频型号不可用"))
		return
	}
	if usesSavedSettings {
		req.VideoParams.Duration = capability.Params.Duration
	}
	durationPlan, planErr := storyboardDurationPlanOf(req, *capability)
	if planErr != nil {
		writeHTTPError(w, invalidRequest(planErr.Error()))
		return
	}
	if !validWorkbenchParams(*req.VideoParams, *capability) {
		writeHTTPError(w, invalidRequest("所选视频型号与参数不匹配"))
		return
	}
	row, created, err := rt.deps.VideoWorkbench.reserveStoryboard(r.Context(), scope.ViewerID, setID, req.RequestID, requestHash, snapshot.Fingerprint, req.VideoModelID, req.VideoParams, durationPlan)
	if err != nil {
		writeStoryboardStoreError(w, err)
		return
	}
	if !created {
		row, err = rt.deps.VideoWorkbench.getStoryboard(r.Context(), scope.ViewerID, setID, req.RequestID)
		if err != nil {
			writeStoryboardStoreError(w, err)
			return
		}
		rt.writeStoryboardRow(w, r, scope.ViewerID, row)
		return
	}

	payload := buildStoryboardChatBody(req.TextModelID, req.VideoModelID, *req.VideoParams, durationPlan, snapshot)
	dispatchCtx, cancel := context.WithDeadline(WithWorkbenchStoryboard(context.WithoutCancel(r.Context())), time.UnixMilli(row.CreatedAt).Add(storyboardDispatchTimeout))
	defer cancel()
	if dispatchCtx.Err() != nil {
		if err := rt.deps.VideoWorkbench.finishStoryboard(r.Context(), scope.ViewerID, setID, req.RequestID, "failed", nil, storyboardInterruptedMessage); err != nil {
			writeStoryboardStoreError(w, err)
			return
		}
		writeHTTPError(w, dispatchFailed(storyboardInterruptedMessage))
		return
	}
	response, dispatchErr := rt.deps.Dispatch.Dispatch(dispatchCtx, DispatchRequest{
		APIKeyID:   snapshot.APIKeyID,
		OwnerID:    scope.ViewerID,
		RemoteAddr: scope.RemoteAddr,
		Path:       "/v1/chat/completions",
		Method:     http.MethodPost,
		Headers:    map[string]string{"content-type": "application/json", "accept": "application/json"},
		Body:       payload,
	})
	if dispatchErr != nil || response == nil || response.Body == nil {
		message := "无法确认文本模型是否接单，请查询原拆镜请求"
		if dispatchErr != nil {
			message = dispatchErr.Error()
		}
		if err := rt.deps.VideoWorkbench.finishStoryboard(r.Context(), scope.ViewerID, setID, req.RequestID, "failed", nil, message); err != nil {
			writeStoryboardStoreError(w, err)
			return
		}
		writeHTTPError(w, dispatchFailed(message))
		return
	}
	resultBody, readErr := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	_ = response.Body.Close()
	if readErr != nil {
		message := "未能完整读取文本拆镜回执"
		if err := rt.deps.VideoWorkbench.finishStoryboard(r.Context(), scope.ViewerID, setID, req.RequestID, "failed", nil, message); err != nil {
			writeStoryboardStoreError(w, err)
			return
		}
		writeHTTPError(w, dispatchFailed(message))
		return
	}
	if response.Status < 200 || response.Status >= 300 {
		message := upstreamDispatchMessage("文本拆镜", response.Status, resultBody)
		if err := rt.deps.VideoWorkbench.finishStoryboard(r.Context(), scope.ViewerID, setID, req.RequestID, "failed", nil, message); err != nil {
			writeStoryboardStoreError(w, err)
			return
		}
		writeHTTPError(w, dispatchFailed(message))
		return
	}
	shots, parseErr := parseStoryboardCompletion(resultBody, snapshot, req.VideoModelID, *req.VideoParams, durationPlan)
	if parseErr != nil {
		message := parseErr.Error()
		if err := rt.deps.VideoWorkbench.finishStoryboard(r.Context(), scope.ViewerID, setID, req.RequestID, "failed", nil, message); err != nil {
			writeStoryboardStoreError(w, err)
			return
		}
		writeHTTPError(w, dispatchFailed(message))
		return
	}
	result := storyboardResponse{RequestID: req.RequestID, Status: "ready", VideoModelID: req.VideoModelID, VideoParams: req.VideoParams, DurationPlan: &durationPlan, Shots: shots}
	stored := storyboardStoredResult{storyboardResponse: result, Fingerprint: snapshot.Fingerprint}
	if err := rt.deps.VideoWorkbench.finishStoryboard(r.Context(), scope.ViewerID, setID, req.RequestID, "ready", stored, ""); err != nil {
		writeStoryboardStoreError(w, err)
		return
	}
	writeOKPayload(w, result)
}

func (rt *playgroundRoutes) videoWorkbenchStoryboardGet(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	row, err := rt.deps.VideoWorkbench.getStoryboard(r.Context(), scope.ViewerID, strings.TrimSpace(r.PathValue("id")), strings.TrimSpace(r.PathValue("requestId")))
	if err != nil {
		writeStoryboardStoreError(w, err)
		return
	}
	rt.writeStoryboardRow(w, r, scope.ViewerID, row)
}

func (rt *playgroundRoutes) videoWorkbenchStoryboardAccept(w http.ResponseWriter, r *http.Request) {
	scope, ok := rt.videoWorkbenchViewer(w, r)
	if !ok {
		return
	}
	body, err := readJSONBody(r, 4<<20)
	if err != nil {
		writeHTTPError(w, invalidRequest("无法读取拆镜审核结果"))
		return
	}
	var req storyboardAcceptRequest
	if err := decodeStoryboardJSON(body, &req); err != nil || len(req.Shots) == 0 {
		writeHTTPError(w, invalidRequest("拆镜审核结果无效"))
		return
	}
	setID := strings.TrimSpace(r.PathValue("id"))
	requestID := strings.TrimSpace(r.PathValue("requestId"))
	shotIDs, err := rt.deps.VideoWorkbench.acceptStoryboard(r.Context(), scope.ViewerID, setID, requestID, req.Shots)
	if err != nil {
		writeStoryboardStoreError(w, err)
		return
	}
	writeOKPayload(w, map[string]any{"shotIds": shotIDs})
}

func decodeStoryboardJSON(body []byte, target any) error {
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

func storyboardIntentHash(req storyboardRequest) string {
	if req.VideoParams != nil {
		raw, _ := json.Marshal([]any{req.TextModelID, req.VideoModelID, req.VideoParams, req.DurationMin, req.DurationMax, req.TargetTotalDuration})
		h := sha256.Sum256(raw)
		return hex.EncodeToString(h[:])
	}
	values := []string{req.TextModelID}
	if req.VideoModelID != "" {
		// 旧客户端原哈希必须保持不变，仅供同一请求恢复。
		values = append(values, req.VideoModelID)
	}
	raw, _ := json.Marshal(values)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

func storyboardDurationPlanOf(req storyboardRequest, model videoWorkbenchModel) (storyboardDurationPlan, error) {
	minimum := req.DurationMin
	maximum := req.DurationMax
	if minimum == 0 {
		minimum = model.MinDuration
	}
	if maximum == 0 {
		maximum = model.MaxDuration
	}
	if minimum < model.MinDuration || maximum > model.MaxDuration || minimum > maximum {
		return storyboardDurationPlan{}, fmt.Errorf("单镜时长范围必须在 %d–%d 秒内", model.MinDuration, model.MaxDuration)
	}
	// 历史请求和旧视频集可能仍携带 targetTotalDuration。它已不再是
	// 拆镜契约的一部分，兼容读取但绝不参与规划，也不回写到新候选。
	return storyboardDurationPlan{Min: minimum, Max: maximum}, nil
}

func storyboardTextModelAvailable(rows []KeyModelRow, modelID string) bool {
	for _, row := range rows {
		if row.Kind == KindChat && row.ModelID == modelID && row.ChatCompletions {
			return true
		}
	}
	return false
}

func buildStoryboardChatBody(textModelID, videoModelID string, videoParams VideoWorkbenchParams, durationPlan storyboardDurationPlan, snapshot storyboardSnapshot) []byte {
	assets := make([]map[string]any, 0, len(snapshot.Assets))
	for _, asset := range snapshot.Assets {
		assets = append(assets, map[string]any{"assetId": asset.ID, "name": asset.Label, "description": asset.Description, "category": asset.Category, "durationMs": asset.DurationMS})
	}
	system := "你是视频导演。根据故事剧本和素材目录拆分视频分镜。只输出 JSON，必须包含 shots 数组，每项必须含 title、scriptExcerpt、visualDescription、duration、referenceAudioAssetIds、missingAssets。每镜 duration 由 AI 在给定单镜范围内决定。不要平均切分，也不要为了凑数量切断动作或对白。按动作单元、对白完整性、情绪停顿和场景转场决定镜头数量。画面描述写镜头、动作、构图、光线和连续性。素材标记 [[asset:素材ID]] 放在对应语义旁，不要统一堆在句尾。referenceAudioAssetIds 是模型参考音频；未参与模型参考的音频不要写入分镜输入。"
	system += "画面描述中的 [[asset:素材ID]] 只引用 category 为 image 的素材；音频只填写在相应的音频数组中，不要插入画面素材标记。"
	system += "每镜还需给出 independentOpening 布尔值。换场、跳时或有意切断上一镜画面时为 true。需要以上一镜结束画面连续起步时为 false。"
	user := map[string]any{
		"brief": snapshot.Brief, "script": snapshot.Script,
		"videoModelId": videoModelID, "videoParams": videoParams, "durationPlan": map[string]int{"min": durationPlan.Min, "max": durationPlan.Max}, "assets": assets,
	}
	if capability, ok := workbenchModelCapability(videoModelID); ok {
		user["referenceAudioMaxDurationMs"] = workbenchReferenceAudioLimit(capability)
	}
	body := map[string]any{"model": textModelID, "messages": []map[string]any{{"role": "system", "content": system}, {"role": "user", "content": storyboardJSONString(user)}}, "stream": false, "response_format": map[string]any{"type": "json_object"}}
	payload, _ := json.Marshal(body)
	return payload
}

func storyboardJSONString(value any) string {
	payload, _ := json.Marshal(value)
	return string(payload)
}

func parseStoryboardCompletion(body []byte, snapshot storyboardSnapshot, videoModelID string, videoParams VideoWorkbenchParams, plans ...storyboardDurationPlan) ([]storyboardShot, error) {
	durationPlan := storyboardDurationPlan{Min: 1, Max: 30}
	if len(plans) > 0 {
		durationPlan = plans[0]
	}
	var envelope struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || len(envelope.Choices) == 0 {
		return nil, errors.New("文本拆镜回执缺少 choices")
	}
	content, err := completionContent(envelope.Choices[0].Message.Content)
	if err != nil {
		return nil, err
	}
	content = strings.TrimSpace(stripJSONFence(content))
	var generated struct {
		Shots []generatedStoryboardShot `json:"shots"`
	}
	if err := json.Unmarshal([]byte(content), &generated); err != nil {
		return nil, errors.New("文本拆镜结果不是合法 JSON")
	}
	if len(generated.Shots) == 0 || len(generated.Shots) > 100 {
		return nil, errors.New("文本拆镜结果的分镜数量必须为 1~100")
	}
	assets := make(map[string]storyboardAsset, len(snapshot.Assets))
	for _, asset := range snapshot.Assets {
		assets[asset.ID] = asset
	}
	out := make([]storyboardShot, 0, len(generated.Shots))
	for _, generatedShot := range generated.Shots {
		description := strings.TrimSpace(generatedShot.VisualDescription)
		if description == "" {
			description = strings.TrimSpace(strings.Join([]string{generatedShot.Scene, generatedShot.Action}, " "))
		}
		if strings.TrimSpace(generatedShot.Title) == "" || (description == "" && len(generatedShot.PromptParts) == 0) {
			return nil, errors.New("文本拆镜结果缺少标题或画面描述")
		}
		if len([]rune(description)) > 4000 {
			return nil, errors.New("分镜画面描述超过 4000 字")
		}
		missing := append([]string{}, generatedShot.MissingAssets...)
		parts := generatedShot.PromptParts
		if len(parts) == 0 {
			var found bool
			parts, found = parseStoryboardAssetMarkers(description)
			if !found {
				var unanchored []string
				parts, unanchored = anchorLegacyStoryboardImages(description, generatedShot.ReferenceAssetIDs, assets)
				missing = append(missing, unanchored...)
			} else {
				anchored := storyboardPromptAssetIDs(parts)
				for _, id := range uniqueStrings(generatedShot.ReferenceAssetIDs) {
					if asset, ok := assets[id]; ok && asset.Category == "audio" && containsString(generatedShot.ReferenceAudioAssetIDs, id) {
						continue
					}
					if !containsString(anchored, id) {
						missing = append(missing, "请在画面描述中插入参考图片 "+id)
					}
				}
			}
		}
		parts, _ = removeAssignedAudioMarkers(parts, generatedShot.ReferenceAudioAssetIDs, assets)
		refs := storyboardPromptAssetIDs(parts)
		audios := generatedShot.ReferenceAudioAssetIDs
		for _, id := range append(append([]string{}, refs...), audios...) {
			asset, ok := assets[id]
			if !ok {
				missing = append(missing, "未知素材 "+id)
				continue
			}
			if containsString(audios, id) && asset.Category != "audio" {
				missing = append(missing, "素材 "+id+" 不是音频")
			}
			if containsString(refs, id) && asset.Category != "image" {
				missing = append(missing, "素材 "+id+" 不是图片")
			}
		}
		params := videoParams
		if generatedShot.Duration > 0 {
			params.Duration = generatedShot.Duration
		} else {
			params.Duration = durationPlan.Min
		}
		input := VideoWorkbenchInput{APIKeyID: snapshot.APIKeyID, ModelID: videoModelID, PromptParts: parts, Params: params, Inputs: VideoWorkbenchMedia{ReferenceAssetIDs: refs, ReferenceAudioAssetIDs: audios, IndependentOpening: generatedShot.IndependentOpening}}
		shot := storyboardShot{Title: strings.TrimSpace(generatedShot.Title), ScriptExcerpt: strings.TrimSpace(generatedShot.ScriptExcerpt), Input: input, MissingAssets: uniqueStrings(missing)}
		if validateAcceptedStoryboardShot(shot, snapshot.APIKeyID, assets) != nil {
			shot.MissingAssets = append(shot.MissingAssets, "素材引用或视频参数无效，请修改后确认")
		}
		if capability, ok := workbenchModelCapability(videoModelID); ok {
			shot.MissingAssets = uniqueStrings(append(shot.MissingAssets, storyboardMediaIssues(input.Inputs, capability, assets)...))
		}
		out = append(out, shot)
	}
	return out, nil
}

var storyboardAssetMarker = regexp.MustCompile(`\[\[asset:([^\[\]]+)\]\]`)

// 音频已作为参考输入时，画面中的重复标记不属于参考图片；不改变音频用途。
func removeAssignedAudioMarkers(parts []VideoWorkbenchPromptPart, reference []string, assets map[string]storyboardAsset) ([]VideoWorkbenchPromptPart, []string) {
	result := make([]VideoWorkbenchPromptPart, 0, len(parts))
	var removed []string
	for _, part := range parts {
		asset, ok := assets[part.AssetID]
		if part.Type == "asset" && ok && asset.Category == "audio" && containsString(reference, part.AssetID) {
			removed = append(removed, part.AssetID)
			continue
		}
		result = append(result, part)
	}
	return result, uniqueStrings(removed)
}

func normalizeStoryboardAssignedAudio(shot *storyboardShot, apiKeyID string, assets map[string]storyboardAsset) {
	parts, removed := removeAssignedAudioMarkers(shot.Input.PromptParts, shot.Input.Inputs.ReferenceAudioAssetIDs, assets)
	if len(removed) == 0 {
		return
	}
	shot.Input.PromptParts = parts
	shot.Input.Inputs.ReferenceAssetIDs = storyboardPromptAssetIDs(parts)
	issues := make([]string, 0, len(shot.MissingAssets))
	for _, issue := range shot.MissingAssets {
		remove := false
		for _, id := range removed {
			if issue == "素材 "+id+" 不是图片" {
				remove = true
				break
			}
		}
		if !remove {
			issues = append(issues, issue)
		}
	}
	shot.MissingAssets = issues
	if validateAcceptedStoryboardShot(*shot, apiKeyID, assets) == nil {
		issues = issues[:0]
		for _, issue := range shot.MissingAssets {
			if issue != "素材引用或视频参数无效，请修改后确认" {
				issues = append(issues, issue)
			}
		}
		shot.MissingAssets = issues
	}
	if model, ok := workbenchModelCapability(shot.Input.ModelID); ok && len(storyboardMediaIssues(shot.Input.Inputs, model, assets)) == 0 {
		issues = issues[:0]
		for _, issue := range shot.MissingAssets {
			if issue != "素材组合不符合所选视频型号，请调整后确认" {
				issues = append(issues, issue)
			}
		}
		shot.MissingAssets = issues
	}
}

func parseStoryboardAssetMarkers(description string) ([]VideoWorkbenchPromptPart, bool) {
	indices := storyboardAssetMarker.FindAllStringSubmatchIndex(description, -1)
	if len(indices) == 0 {
		return nil, false
	}
	parts := make([]VideoWorkbenchPromptPart, 0, len(indices)*2+1)
	pos := 0
	for _, index := range indices {
		if index[0] > pos {
			parts = append(parts, VideoWorkbenchPromptPart{Type: "text", Text: description[pos:index[0]]})
		}
		parts = append(parts, VideoWorkbenchPromptPart{Type: "asset", AssetID: description[index[2]:index[3]]})
		pos = index[1]
	}
	if pos < len(description) {
		parts = append(parts, VideoWorkbenchPromptPart{Type: "text", Text: description[pos:]})
	}
	return parts, true
}

type generatedStoryboardShot struct {
	IndependentOpening     bool                       `json:"independentOpening"`
	Title                  string                     `json:"title"`
	ScriptExcerpt          string                     `json:"scriptExcerpt"`
	Scene                  string                     `json:"scene"`
	Action                 string                     `json:"action"`
	VisualDescription      string                     `json:"visualDescription"`
	PromptParts            []VideoWorkbenchPromptPart `json:"promptParts"`
	Duration               int                        `json:"duration"`
	AspectRatio            string                     `json:"aspectRatio"`
	Resolution             string                     `json:"resolution"`
	ReferenceAssetIDs      []string                   `json:"referenceAssetIds"`
	ReferenceAudioAssetIDs []string                   `json:"referenceAudioAssetIds"`
	MissingAssets          []string                   `json:"missingAssets"`
}

// 旧结果只有文本和图片 ID 列表。仅在名称能唯一识别素材、且文本确实出现
// 名称时锚定；无法匹配的图片交由用户处理，不在文本末尾伪造引用位置。
func anchorLegacyStoryboardImages(description string, ids []string, assets map[string]storyboardAsset) ([]VideoWorkbenchPromptPart, []string) {
	type match struct {
		id, label  string
		start, end int
	}
	names := map[string]int{}
	for _, asset := range assets {
		if asset.Category != "image" {
			continue
		}
		for _, name := range storyboardAssetNames(asset.Label) {
			names[name]++
		}
	}
	matches := []match{}
	unanchored := []string{}
	for _, id := range uniqueStrings(ids) {
		asset, ok := assets[id]
		best := match{start: -1}
		if ok && asset.Category == "image" {
			for _, name := range storyboardAssetNames(asset.Label) {
				if names[name] != 1 {
					continue
				}
				if index := strings.Index(description, name); index >= 0 && (best.start < 0 || index < best.start || (index == best.start && len(name) > len(best.label))) {
					best = match{id: id, label: name, start: index, end: index + len(name)}
				}
			}
		}
		if best.start < 0 {
			unanchored = append(unanchored, "请在画面描述中插入参考图片 "+id)
			continue
		}
		matches = append(matches, best)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].start != matches[j].start {
			return matches[i].start < matches[j].start
		}
		return matches[i].end > matches[j].end
	})
	parts := []VideoWorkbenchPromptPart{}
	pos := 0
	for _, item := range matches {
		if item.start < pos {
			unanchored = append(unanchored, "请在画面描述中插入参考图片 "+item.id)
			continue
		}
		parts = append(parts, VideoWorkbenchPromptPart{Type: "text", Text: description[pos:item.end]}, VideoWorkbenchPromptPart{Type: "asset", AssetID: item.id})
		pos = item.end
	}
	if pos < len(description) || len(parts) == 0 {
		parts = append(parts, VideoWorkbenchPromptPart{Type: "text", Text: description[pos:]})
	}
	return parts, unanchored
}

func storyboardAssetNames(label string) []string {
	label = strings.TrimSpace(label)
	if label == "" {
		return nil
	}
	names := []string{label}
	for _, prefix := range []string{"角色 · ", "场景 · ", "道具 · "} {
		if strings.HasPrefix(label, prefix) {
			name := strings.TrimSpace(strings.TrimPrefix(label, prefix))
			if name != "" && name != label {
				names = append(names, name)
			}
			break
		}
	}
	return names
}

func storyboardPromptAssetIDs(parts []VideoWorkbenchPromptPart) []string {
	ids := make([]string, 0)
	seen := map[string]bool{}
	for _, part := range parts {
		if part.Type == "asset" && !seen[part.AssetID] {
			seen[part.AssetID] = true
			ids = append(ids, part.AssetID)
		}
	}
	return ids
}

func completionContent(raw json.RawMessage) (string, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, part := range parts {
			if part.Type == "text" {
				b.WriteString(part.Text)
			}
		}
		if b.Len() > 0 {
			return b.String(), nil
		}
	}
	return "", errors.New("文本拆镜回执缺少 message.content")
}

func stripJSONFence(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "```") {
		value = strings.TrimPrefix(value, "```")
		if index := strings.IndexByte(value, '\n'); index >= 0 {
			value = value[index+1:]
		}
		value = strings.TrimSuffix(strings.TrimSpace(value), "```")
	}
	return strings.TrimSpace(value)
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func storyboardResponseFromRow(row storyboardRow) storyboardResponse {
	var response storyboardResponse
	if len(row.ResultJSON) > 0 {
		_ = json.Unmarshal(row.ResultJSON, &response)
	}
	if response.RequestID == "" {
		response.RequestID = row.RequestID
	}
	response.Status = row.Status
	if response.Message == "" {
		response.Message = row.ErrorMessage
	}
	return response
}

// 旧版 ready 候选尾部曾按参考列表附加图片。读取时只投影可明确匹配的
// 语义位置，不改原记录；accepted 记录和已保存分镜保持原样。
func (rt *playgroundRoutes) writeStoryboardRow(w http.ResponseWriter, r *http.Request, viewerID string, row storyboardRow) {
	response := storyboardResponseFromRow(row)
	var stored storyboardStoredResult
	if row.Status == "ready" && json.Unmarshal(row.ResultJSON, &stored) == nil {
		snapshot, err := rt.deps.VideoWorkbench.loadStoryboardSnapshot(r.Context(), viewerID, row.SetID)
		if err != nil {
			writeStoryboardStoreError(w, err)
			return
		}
		assets := make(map[string]storyboardAsset, len(snapshot.Assets))
		for _, asset := range snapshot.Assets {
			assets[asset.ID] = asset
		}
		for i := range response.Shots {
			if stored.VideoParams == nil {
				normalizeLegacyStoryboardShot(&response.Shots[i], assets)
			}
			normalizeStoryboardAssignedAudio(&response.Shots[i], snapshot.APIKeyID, assets)
		}
	}
	writeOKPayload(w, response)
}

func normalizeLegacyStoryboardShot(shot *storyboardShot, assets map[string]storyboardAsset) {
	parts := shot.Input.PromptParts
	// 仅当整体符合旧生成器的单段文本加成对尾缀形态时重建锚点。
	end := len(parts)
	for end >= 3 && parts[end-1].Type == "asset" && parts[end-2].Type == "text" && parts[end-2].Text == " " {
		end -= 2
	}
	if end == 1 && end < len(parts) && parts[0].Type == "text" {
		parts = parts[:end]
	}
	if len(parts) == 1 && parts[0].Type == "text" {
		var missing []string
		parts, missing = anchorLegacyStoryboardImages(parts[0].Text, shot.Input.Inputs.ReferenceAssetIDs, assets)
		shot.MissingAssets = uniqueStrings(append(shot.MissingAssets, missing...))
	}
	shot.Input.PromptParts = parts
	shot.Input.Inputs.ReferenceAssetIDs = storyboardPromptAssetIDs(parts)
}

func writeStoryboardStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrVideoWorkbenchStoryboardConflict):
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_storyboard_idempotency_conflict", Message: "该拆镜请求编号已用于不同的剧本或素材快照"})
	case errors.Is(err, ErrVideoWorkbenchStoryboardStale):
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_storyboard_stale", Message: "剧本、素材或分镜已变化，请刷新后重新审核"})
	case errors.Is(err, ErrVideoWorkbenchStoryboardHasShots):
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_storyboard_has_shots", Message: "视频集已有分镜，请先删除全部分镜后再拆镜"})
	case errors.Is(err, ErrVideoWorkbenchStoryboardState):
		writeHTTPError(w, &HTTPError{Status: 409, Code: "playground_storyboard_state_changed", Message: "拆镜请求状态已变化，请刷新"})
	case errors.Is(err, ErrVideoWorkbenchStoryboardInvalid):
		writeHTTPError(w, invalidRequest("拆镜审核结果包含无效分镜"))
	default:
		writeWorkbenchStoreError(w, err)
	}
}

func (s *PGVideoWorkbenchStore) loadStoryboardSnapshot(ctx context.Context, viewerID, setID string) (storyboardSnapshot, error) {
	if err := validateArtifactViewer(viewerID); err != nil {
		return storyboardSnapshot{}, err
	}
	if !s.available() {
		return storyboardSnapshot{}, ErrVideoWorkbenchStoreUnavailable
	}
	return loadStoryboardSnapshotQuery(ctx, s.db, viewerID, setID, false)
}

func loadStoryboardSnapshotQuery(ctx context.Context, db *sql.DB, viewerID, setID string, lock bool) (storyboardSnapshot, error) {
	if strings.TrimSpace(setID) == "" {
		return storyboardSnapshot{}, ErrVideoWorkbenchNotFound
	}
	query := `SELECT id,name,brief,script,api_key_id,updated_at,generation_settings FROM ` + videoWorkbenchSetsTable + ` WHERE system_account_id=$1 AND id=$2`
	if lock {
		query += " FOR UPDATE"
	}
	var snapshot storyboardSnapshot
	if err := scanStoryboardSet(db.QueryRowContext(ctx, query, viewerID, setID), &snapshot); err != nil {
		return storyboardSnapshot{}, err
	}
	assetRows, err := db.QueryContext(ctx, `SELECT id,category,label,description,checksum,duration_ms,external_url FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND archived=false ORDER BY created_at,id`, viewerID, setID)
	if err != nil {
		return storyboardSnapshot{}, err
	}
	for assetRows.Next() {
		var asset storyboardAsset
		if err := assetRows.Scan(&asset.ID, &asset.Category, &asset.Label, &asset.Description, &asset.Checksum, &asset.DurationMS, &asset.ExternalURL); err != nil {
			assetRows.Close()
			return storyboardSnapshot{}, err
		}
		snapshot.Assets = append(snapshot.Assets, asset)
	}
	if err := assetRows.Err(); err != nil {
		assetRows.Close()
		return storyboardSnapshot{}, err
	}
	assetRows.Close()
	shotRows, err := db.QueryContext(ctx, `SELECT id,sort_index,updated_at,draft_input FROM `+videoWorkbenchShotsTable+` WHERE system_account_id=$1 AND set_id=$2 ORDER BY sort_index,id`, viewerID, setID)
	if err != nil {
		return storyboardSnapshot{}, err
	}
	for shotRows.Next() {
		var shot storyboardSnapshotShot
		if err := shotRows.Scan(&shot.ID, &shot.SortIndex, &shot.UpdatedAt, &shot.Draft); err != nil {
			shotRows.Close()
			return storyboardSnapshot{}, err
		}
		snapshot.Shots = append(snapshot.Shots, shot)
	}
	if err := shotRows.Err(); err != nil {
		shotRows.Close()
		return storyboardSnapshot{}, err
	}
	shotRows.Close()
	snapshot.Fingerprint = fingerprintStoryboardSnapshot(snapshot)
	return snapshot, nil
}

func fingerprintStoryboardSnapshot(snapshot storyboardSnapshot) string {
	h := sha256.New()
	write := func(value string) {
		_, _ = fmt.Fprintf(h, "%d:", len(value))
		_, _ = io.WriteString(h, value)
	}
	write(snapshot.SetID)
	write(snapshot.Name)
	write(snapshot.Brief)
	write(snapshot.Script)
	write(snapshot.APIKeyID)
	write(strconv.FormatInt(snapshot.UpdatedAt, 10))
	if snapshot.GenerationSettings != nil {
		settings, _ := json.Marshal(snapshot.GenerationSettings)
		write("generation_settings")
		write(string(settings))
	}
	for _, asset := range snapshot.Assets {
		write(asset.ID)
		write(asset.Category)
		write(asset.Label)
		write(asset.Description)
		write(asset.Checksum)
		write(strconv.FormatInt(asset.DurationMS, 10))
	}
	for _, shot := range snapshot.Shots {
		write(shot.ID)
		write(strconv.Itoa(shot.SortIndex))
		write(strconv.FormatInt(shot.UpdatedAt, 10))
		write(string(shot.Draft))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *PGVideoWorkbenchStore) reserveStoryboard(ctx context.Context, viewerID, setID, requestID, requestHash, fingerprint, videoModelID string, videoParams *VideoWorkbenchParams, durationPlan storyboardDurationPlan) (storyboardRow, bool, error) {
	if !s.available() {
		return storyboardRow{}, false, ErrVideoWorkbenchStoreUnavailable
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return storyboardRow{}, false, err
	}
	defer tx.Rollback()
	snapshot, err := loadStoryboardSnapshotTx(ctx, tx, viewerID, setID)
	if err != nil {
		return storyboardRow{}, false, err
	}
	var row storyboardRow
	err = tx.QueryRowContext(ctx, `SELECT system_account_id,set_id,request_id,request_hash,status,result_json,error_message,created_at,updated_at FROM `+videoWorkbenchStoryboardsTable+` WHERE system_account_id=$1 AND set_id=$2 AND request_id=$3`, viewerID, setID, requestID).Scan(&row.ViewerID, &row.SetID, &row.RequestID, &row.RequestHash, &row.Status, &row.ResultJSON, &row.ErrorMessage, &row.CreatedAt, &row.UpdatedAt)
	if err == nil {
		if row.RequestHash != requestHash {
			return storyboardRow{}, false, ErrVideoWorkbenchStoryboardConflict
		}
		return row, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return storyboardRow{}, false, err
	}
	if len(snapshot.Shots) > 0 {
		return storyboardRow{}, false, ErrVideoWorkbenchStoryboardHasShots
	}
	if snapshot.Fingerprint != fingerprint {
		return storyboardRow{}, false, ErrVideoWorkbenchStoryboardStale
	}
	now := time.Now().UnixMilli()
	initial, _ := json.Marshal(storyboardStoredResult{storyboardResponse: storyboardResponse{VideoModelID: videoModelID, VideoParams: videoParams, DurationPlan: &durationPlan}, Fingerprint: fingerprint})
	_, err = tx.ExecContext(ctx, `INSERT INTO `+videoWorkbenchStoryboardsTable+` (system_account_id,set_id,request_id,request_hash,status,result_json,error_message,created_at,updated_at) VALUES($1,$2,$3,$4,'running',$5::jsonb,'',$6,$6)`, viewerID, setID, requestID, requestHash, string(initial), now)
	if err != nil {
		return storyboardRow{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return storyboardRow{}, false, err
	}
	return storyboardRow{ViewerID: viewerID, SetID: setID, RequestID: requestID, RequestHash: requestHash, Status: "running", ResultJSON: initial, CreatedAt: now, UpdatedAt: now}, true, nil
}

func scanStoryboardSet(row *sql.Row, snapshot *storyboardSnapshot) error {
	var raw []byte
	err := row.Scan(&snapshot.SetID, &snapshot.Name, &snapshot.Brief, &snapshot.Script, &snapshot.APIKeyID, &snapshot.UpdatedAt, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrVideoWorkbenchNotFound
	}
	if err != nil || len(raw) == 0 {
		return err
	}
	return json.Unmarshal(raw, &snapshot.GenerationSettings)
}

func loadStoryboardSnapshotTx(ctx context.Context, tx *sql.Tx, viewerID, setID string) (storyboardSnapshot, error) {
	query := `SELECT id,name,brief,script,api_key_id,updated_at,generation_settings FROM ` + videoWorkbenchSetsTable + ` WHERE system_account_id=$1 AND id=$2 FOR UPDATE`
	var snapshot storyboardSnapshot
	if err := scanStoryboardSet(tx.QueryRowContext(ctx, query, viewerID, setID), &snapshot); err != nil {
		return storyboardSnapshot{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,category,label,description,checksum,duration_ms FROM juhe_business.playground_video_assets WHERE system_account_id=$1 AND set_id=$2 AND archived=false ORDER BY created_at,id`, viewerID, setID)
	if err != nil {
		return storyboardSnapshot{}, err
	}
	for rows.Next() {
		var asset storyboardAsset
		if err := rows.Scan(&asset.ID, &asset.Category, &asset.Label, &asset.Description, &asset.Checksum, &asset.DurationMS); err != nil {
			rows.Close()
			return storyboardSnapshot{}, err
		}
		snapshot.Assets = append(snapshot.Assets, asset)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return storyboardSnapshot{}, err
	}
	rows.Close()
	shotRows, err := tx.QueryContext(ctx, `SELECT id,sort_index,updated_at,draft_input FROM `+videoWorkbenchShotsTable+` WHERE system_account_id=$1 AND set_id=$2 ORDER BY sort_index,id FOR UPDATE`, viewerID, setID)
	if err != nil {
		return storyboardSnapshot{}, err
	}
	for shotRows.Next() {
		var shot storyboardSnapshotShot
		if err := shotRows.Scan(&shot.ID, &shot.SortIndex, &shot.UpdatedAt, &shot.Draft); err != nil {
			shotRows.Close()
			return storyboardSnapshot{}, err
		}
		snapshot.Shots = append(snapshot.Shots, shot)
	}
	if err := shotRows.Err(); err != nil {
		shotRows.Close()
		return storyboardSnapshot{}, err
	}
	shotRows.Close()
	snapshot.Fingerprint = fingerprintStoryboardSnapshot(snapshot)
	return snapshot, nil
}

func (s *PGVideoWorkbenchStore) finishStoryboard(ctx context.Context, viewerID, setID, requestID, status string, result any, message string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storyboardSaveTimeout)
	defer cancel()
	var payload []byte
	var err error
	if result != nil {
		payload, err = json.Marshal(result)
		if err != nil {
			return err
		}
	} else {
		payload = nil
	}
	var resultJSON any
	if payload != nil {
		resultJSON = string(payload)
	}
	updated, err := s.db.ExecContext(ctx, `UPDATE `+videoWorkbenchStoryboardsTable+` SET status=$4,result_json=COALESCE($5::jsonb,result_json),error_message=$6,updated_at=$7 WHERE system_account_id=$1 AND set_id=$2 AND request_id=$3 AND status='running'`, viewerID, setID, requestID, status, resultJSON, message, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrVideoWorkbenchStoryboardState
	}
	return nil
}

func (s *PGVideoWorkbenchStore) getStoryboard(ctx context.Context, viewerID, setID, requestID string) (storyboardRow, error) {
	if !s.available() {
		return storyboardRow{}, ErrVideoWorkbenchStoreUnavailable
	}
	var row storyboardRow
	err := s.db.QueryRowContext(ctx, `SELECT system_account_id,set_id,request_id,request_hash,status,result_json,error_message,created_at,updated_at FROM `+videoWorkbenchStoryboardsTable+` WHERE system_account_id=$1 AND set_id=$2 AND request_id=$3`, viewerID, setID, requestID).Scan(&row.ViewerID, &row.SetID, &row.RequestID, &row.RequestHash, &row.Status, &row.ResultJSON, &row.ErrorMessage, &row.CreatedAt, &row.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return storyboardRow{}, ErrVideoWorkbenchNotFound
	}
	if err == nil && row.Status == "running" && row.CreatedAt <= time.Now().Add(-storyboardDispatchTimeout-storyboardRecoveryCushion).UnixMilli() {
		now := time.Now().UnixMilli()
		_, err = s.db.ExecContext(ctx, `UPDATE `+videoWorkbenchStoryboardsTable+` SET status='failed',error_message=$4,updated_at=$5 WHERE system_account_id=$1 AND set_id=$2 AND request_id=$3 AND status='running' AND created_at<=$6`, viewerID, setID, requestID, storyboardInterruptedMessage, now, time.Now().Add(-storyboardDispatchTimeout-storyboardRecoveryCushion).UnixMilli())
		if err != nil {
			return storyboardRow{}, err
		}
		err = s.db.QueryRowContext(ctx, `SELECT system_account_id,set_id,request_id,request_hash,status,result_json,error_message,created_at,updated_at FROM `+videoWorkbenchStoryboardsTable+` WHERE system_account_id=$1 AND set_id=$2 AND request_id=$3`, viewerID, setID, requestID).Scan(&row.ViewerID, &row.SetID, &row.RequestID, &row.RequestHash, &row.Status, &row.ResultJSON, &row.ErrorMessage, &row.CreatedAt, &row.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return storyboardRow{}, ErrVideoWorkbenchNotFound
		}
	}
	return row, err
}

func (s *PGVideoWorkbenchStore) acceptStoryboard(ctx context.Context, viewerID, setID, requestID string, shots []storyboardShot) ([]string, error) {
	if !s.available() {
		return nil, ErrVideoWorkbenchStoreUnavailable
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	snapshot, err := loadStoryboardSnapshotTx(ctx, tx, viewerID, setID)
	if err != nil {
		return nil, err
	}
	row, err := getStoryboardTx(ctx, tx, viewerID, setID, requestID)
	if err != nil {
		return nil, err
	}
	if row.Status == "accepted" {
		var accepted storyboardResponse
		if json.Unmarshal(row.ResultJSON, &accepted) == nil && len(accepted.ShotIDs) > 0 {
			return accepted.ShotIDs, nil
		}
		return nil, ErrVideoWorkbenchStoryboardState
	}
	if row.Status != "ready" {
		return nil, ErrVideoWorkbenchStoryboardState
	}
	if len(snapshot.Shots) > 0 {
		return nil, ErrVideoWorkbenchStoryboardHasShots
	}
	var stored storyboardStoredResult
	if err := json.Unmarshal(row.ResultJSON, &stored); err != nil || stored.Fingerprint == "" {
		return nil, ErrVideoWorkbenchStoryboardState
	}
	if snapshot.Fingerprint != stored.Fingerprint {
		return nil, ErrVideoWorkbenchStoryboardStale
	}
	if len(shots) == 0 || len(shots) > 100 {
		return nil, ErrVideoWorkbenchStoryboardInvalid
	}
	assets := make(map[string]storyboardAsset, len(snapshot.Assets))
	for _, asset := range snapshot.Assets {
		assets[asset.ID] = asset
	}
	next := 0
	for _, existing := range snapshot.Shots {
		if existing.SortIndex >= next {
			next = existing.SortIndex + 1
		}
	}
	shotIDs := make([]string, 0, len(shots))
	for i := range shots {
		shot := &shots[i]
		if stored.VideoParams == nil {
			normalizeLegacyStoryboardShot(shot, assets)
		} else if shot.Input.ModelID != stored.VideoModelID || !storyboardParamsCompatible(shot.Input.Params, *stored.VideoParams, stored.DurationPlan) {
			return nil, ErrVideoWorkbenchStoryboardInvalid
		}
		if err := validateAcceptedStoryboardShot(*shot, snapshot.APIKeyID, assets); err != nil {
			return nil, err
		}
		if capability, ok := workbenchModelCapability(shot.Input.ModelID); ok && len(storyboardMediaIssues(shot.Input.Inputs, capability, assets)) > 0 {
			return nil, ErrVideoWorkbenchStoryboardInvalid
		}
		if err := lockAndValidateVideoWorkbenchAssets(ctx, tx, viewerID, setID, shot.Input); err != nil {
			return nil, ErrVideoWorkbenchStoryboardInvalid
		}
		shot.Input.MissingAssets = uniqueStrings(shot.MissingAssets)
		id, err := newArtifactID()
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(shot.Input)
		if err != nil {
			return nil, err
		}
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+videoWorkbenchShotsTable+` (system_account_id,id,set_id,sort_index,title,script_excerpt,draft_input,latest_generation_id,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,'',$8,$8)`, viewerID, id, setID, next, shot.Title, shot.ScriptExcerpt, string(raw), now); err != nil {
			return nil, err
		}
		if _, err := insertPendingVideoVersion(ctx, tx, viewerID, setID, id, shot.Input, now); err != nil {
			return nil, err
		}
		shotIDs = append(shotIDs, id)
		next++
	}
	now := time.Now().UnixMilli()
	accepted := storyboardResponse{RequestID: requestID, Status: "accepted", VideoModelID: stored.VideoModelID, VideoParams: stored.VideoParams, DurationPlan: stored.DurationPlan, Shots: shots, ShotIDs: shotIDs}
	rawAccepted, err := json.Marshal(accepted)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+videoWorkbenchSetsTable+` SET updated_at=GREATEST(updated_at+1,$3) WHERE system_account_id=$1 AND id=$2`, viewerID, setID, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+videoWorkbenchStoryboardsTable+` SET status='accepted',result_json=$4::jsonb,error_message='',updated_at=$5 WHERE system_account_id=$1 AND set_id=$2 AND request_id=$3`, viewerID, setID, requestID, string(rawAccepted), now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return shotIDs, nil
}

func getStoryboardTx(ctx context.Context, tx *sql.Tx, viewerID, setID, requestID string) (storyboardRow, error) {
	var row storyboardRow
	err := tx.QueryRowContext(ctx, `SELECT system_account_id,set_id,request_id,request_hash,status,result_json,error_message,created_at,updated_at FROM `+videoWorkbenchStoryboardsTable+` WHERE system_account_id=$1 AND set_id=$2 AND request_id=$3 FOR UPDATE`, viewerID, setID, requestID).Scan(&row.ViewerID, &row.SetID, &row.RequestID, &row.RequestHash, &row.Status, &row.ResultJSON, &row.ErrorMessage, &row.CreatedAt, &row.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return storyboardRow{}, ErrVideoWorkbenchNotFound
	}
	return row, err
}

func validateAcceptedStoryboardShot(shot storyboardShot, apiKeyID string, assets map[string]storyboardAsset) error {
	if strings.TrimSpace(shot.Title) == "" || len([]rune(shot.Title)) > 200 || len([]rune(shot.ScriptExcerpt)) > 10000 || len(shot.MissingAssets) > 100 {
		return ErrVideoWorkbenchStoryboardInvalid
	}
	for _, note := range shot.MissingAssets {
		if len([]rune(note)) > 4000 {
			return ErrVideoWorkbenchStoryboardInvalid
		}
	}
	if shot.Input.APIKeyID != apiKeyID || shot.Input.ReplayFromGenerationID != "" || len(shot.Input.AssetSnapshots) > 0 {
		return ErrVideoWorkbenchStoryboardInvalid
	}
	params := shot.Input.Params
	if params.Duration < 1 || params.Duration > 30 || strings.TrimSpace(params.AspectRatio) == "" || len(params.AspectRatio) > 32 || strings.TrimSpace(params.Resolution) == "" || len(params.Resolution) > 32 || strings.ContainsAny(params.AspectRatio+params.Resolution, "\r\n\x00") {
		return ErrVideoWorkbenchStoryboardInvalid
	}
	if len(shot.Input.PromptParts) == 0 {
		return ErrVideoWorkbenchStoryboardInvalid
	}
	references := make(map[string]videoWorkbenchAssetReference, len(assets))
	for id, asset := range assets {
		references[id] = videoWorkbenchAssetReference{Category: asset.Category, URL: asset.ExternalURL}
	}
	compiled, err := compileWorkbenchPrompt(shot.Input.PromptParts, references)
	if err != nil {
		return ErrVideoWorkbenchStoryboardInvalid
	}
	derived := compiled.ImageIDs
	if len(derived) != len(shot.Input.Inputs.ReferenceAssetIDs) {
		return ErrVideoWorkbenchStoryboardInvalid
	}
	for i, id := range derived {
		if shot.Input.Inputs.ReferenceAssetIDs[i] != id {
			return ErrVideoWorkbenchStoryboardInvalid
		}
	}
	seen := map[string]bool{}
	for _, ids := range [][]string{shot.Input.Inputs.ReferenceAssetIDs, shot.Input.Inputs.ReferenceAudioAssetIDs, shot.Input.Inputs.ReferenceVideoAssetIDs} {
		if len(ids) > 50 {
			return ErrVideoWorkbenchStoryboardInvalid
		}
		for _, id := range ids {
			if !sanitizeArtifactID(id) || seen[id] {
				return ErrVideoWorkbenchStoryboardInvalid
			}
			seen[id] = true
		}
	}
	seenVideos := map[string]bool{}
	for _, url := range shot.Input.Inputs.ReferenceVideoURLs {
		if seenVideos[url] || gatewaymedia.ValidateArtifactURL(url) != nil {
			return ErrVideoWorkbenchStoryboardInvalid
		}
		seenVideos[url] = true
	}
	if frame := shot.Input.Inputs.FirstFrame; frame != nil {
		if frame.Source != "asset" || !sanitizeArtifactID(frame.AssetID) || frame.SourceGenerationID != "" || seen[frame.AssetID] || len(shot.Input.Inputs.ReferenceVideoURLs) > 0 {
			return ErrVideoWorkbenchStoryboardInvalid
		}
	}
	for id, category := range shot.Input.Inputs.assetRoles() {
		if assets[id].Category != category {
			return ErrVideoWorkbenchStoryboardInvalid
		}
	}
	return nil
}

func storyboardParamsEqual(a, b VideoWorkbenchParams) bool {
	if (a.Audio == nil) != (b.Audio == nil) {
		return false
	}
	if a.Audio != nil && *a.Audio != *b.Audio {
		return false
	}
	return a.Duration == b.Duration && a.AspectRatio == b.AspectRatio && a.Resolution == b.Resolution && a.ReturnLastFrame == b.ReturnLastFrame
}

func storyboardDurationAllowed(duration int, plan *storyboardDurationPlan) bool {
	if plan == nil {
		return duration >= 1 && duration <= 30
	}
	return duration >= plan.Min && duration <= plan.Max
}

func storyboardParamsCompatible(a, b VideoWorkbenchParams, plan *storyboardDurationPlan) bool {
	if !storyboardDurationAllowed(a.Duration, plan) {
		return false
	}
	if plan == nil {
		return storyboardParamsEqual(a, b)
	}
	b.Duration = a.Duration
	return storyboardParamsEqual(a, b)
}

// 候选保留原引用供用户调整，接受时对可识别型号使用与生成入口相同的约束。
func storyboardMediaIssues(media VideoWorkbenchMedia, model videoWorkbenchModel, assets map[string]storyboardAsset) []string {
	var issues []string
	if !validWorkbenchMedia(media, model) {
		issues = append(issues, "素材组合不符合所选视频型号，请调整后确认")
	}
	var total int64
	limit := workbenchReferenceAudioLimit(model)
	for _, id := range media.ReferenceAudioAssetIDs {
		asset, ok := assets[id]
		if !ok || asset.Category != "audio" {
			continue // 通用素材校验已报告未知素材和类别错误。
		}
		total += asset.DurationMS
		if asset.DurationMS < 2000 {
			issues = append(issues, "参考音频 "+id+" 不足 2 秒，请调整后确认")
		}
	}
	if total > limit {
		issues = append(issues, fmt.Sprintf("参考音频总时长超过 %d 秒，请调整后确认", limit/1000))
	}
	return issues
}
