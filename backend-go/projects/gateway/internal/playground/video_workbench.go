package playground

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaymedia"
)

type VideoWorkbenchPromptPart struct {
	Type    string `json:"type"`
	Text    string `json:"text,omitempty"`
	AssetID string `json:"assetId,omitempty"`
	// URL is the public reference-video address for type=video_url. Ark's
	// video_url accepts public URLs or asset:// IDs, not Base64 data URLs.
	URL string `json:"url,omitempty"`
}

type VideoWorkbenchParams struct {
	Duration        int    `json:"duration"`
	AspectRatio     string `json:"aspectRatio"`
	Resolution      string `json:"resolution"`
	Audio           *bool  `json:"audio,omitempty"`
	ReturnLastFrame bool   `json:"returnLastFrame,omitempty"`
}

type VideoWorkbenchFirstFrame struct {
	Source             string `json:"source"`
	AssetID            string `json:"assetId,omitempty"`
	SourceGenerationID string `json:"sourceGenerationId,omitempty"`
}

type VideoWorkbenchMedia struct {
	ReferenceAssetIDs      []string                  `json:"referenceAssetIds,omitempty"`
	ReferenceAudioAssetIDs []string                  `json:"referenceAudioAssetIds,omitempty"`
	ReferenceVideoAssetIDs []string                  `json:"referenceVideoAssetIds,omitempty"`
	ReferenceVideoURLs     []string                  `json:"referenceVideoUrls,omitempty"`
	FirstFrame             *VideoWorkbenchFirstFrame `json:"firstFrame,omitempty"`
	IndependentOpening     bool                      `json:"independentOpening,omitempty"`
}

func (media VideoWorkbenchMedia) assetRoles() map[string]string {
	roles := make(map[string]string)
	for _, id := range media.ReferenceAssetIDs {
		roles[id] = "image"
	}
	for _, id := range media.ReferenceAudioAssetIDs {
		roles[id] = "audio"
	}
	for _, id := range media.ReferenceVideoAssetIDs {
		roles[id] = "video"
	}
	if media.FirstFrame != nil && media.FirstFrame.AssetID != "" {
		roles[media.FirstFrame.AssetID] = "image"
	}
	return roles
}

type VideoWorkbenchInput struct {
	APIKeyID               string                        `json:"apiKeyId"`
	ModelID                string                        `json:"modelId"`
	PromptParts            []VideoWorkbenchPromptPart    `json:"promptParts"`
	Params                 VideoWorkbenchParams          `json:"params"`
	Inputs                 VideoWorkbenchMedia           `json:"inputs,omitempty"`
	ReplayFromGenerationID string                        `json:"replayFromGenerationId,omitempty"`
	AssetSnapshots         []VideoWorkbenchAssetSnapshot `json:"assetSnapshots,omitempty"`
	MissingAssets          []string                      `json:"missingAssets,omitempty"`
}

type VideoWorkbenchAssetSnapshot struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Category    string `json:"category"`
	Checksum    string `json:"checksum"`
	URL         string `json:"url,omitempty"`
	Role        string `json:"role"`
}

type videoWorkbenchContextKey struct{}
type videoWorkbenchTailContextKey struct{}

func IsWorkbenchVideoTail(ctx context.Context) bool {
	wantTail, _ := ctx.Value(videoWorkbenchTailContextKey{}).(bool)
	return wantTail
}

// WithWorkbenchVideoCreate marks the in-process /v1 request created by the
// video workbench. The marker is private to this package so ordinary client
// requests cannot opt into workbench-only dispatch semantics.
func WithWorkbenchVideoCreate(ctx context.Context) context.Context {
	return context.WithValue(ctx, videoWorkbenchContextKey{}, true)
}

func IsWorkbenchVideoCreate(ctx context.Context) bool {
	value, _ := ctx.Value(videoWorkbenchContextKey{}).(bool)
	return value
}

func WorkbenchVideoModelAllowed(model string) bool {
	switch model {
	case "doubao-seedance-2-0-260128", "doubao-seedance-2-0-mini-260615", "doubao-seedance-2-5-260628":
		return true
	default:
		return false
	}
}

type videoWorkbenchCreateRequest struct {
	SetID                        string `json:"setId,omitempty"`
	RequestID                    string `json:"requestId"`
	VersionID                    string `json:"versionId,omitempty"`
	ExpectedPreviousGenerationID string `json:"expectedPreviousGenerationId,omitempty"`
	VideoWorkbenchInput
}

var (
	reservedWorkbenchImage = regexp.MustCompile("(?i)@image[0-9]+")
	reservedWorkbenchAudio = regexp.MustCompile("(?i)@audio[0-9]+")
	reservedWorkbenchVideo = regexp.MustCompile("(?i)@video[0-9]+")
)

func workbenchImageToken(index int) string { return fmt.Sprintf("@Image%d", index) }
func workbenchAudioToken(index int) string { return fmt.Sprintf("@Audio%d", index) }
func workbenchVideoToken(index int) string { return fmt.Sprintf("@Video%d", index) }

type workbenchCompiledPrompt struct {
	Text      string
	ImageIDs  []string
	AudioIDs  []string
	VideoIDs  []string
	VideoURLs []string
}

// videoWorkbenchAssetReference is the compile-time view of one prompt-bound
// asset: its persisted category plus the public URL when the asset is a
// reference video (video assets store only a URL, never bytes).
type videoWorkbenchAssetReference struct {
	Category string
	URL      string
}

// compileWorkbenchPrompt is the single numbering authority for prompt-bound
// references. Images, reference audio, and reference videos each get their own
// 1-based sequence in first-appearance order. The same asset/URL reused in the
// prompt keeps one number, so the model sees stable @ImageN/@AudioN/@VideoN
// tokens while the adapter receives one typed part per unique reference.
func compileWorkbenchPrompt(parts []VideoWorkbenchPromptPart, refs map[string]videoWorkbenchAssetReference) (workbenchCompiledPrompt, *HTTPError) {
	var compiled strings.Builder
	var literalText strings.Builder
	result := workbenchCompiledPrompt{}
	indices := map[string]int{}
	counters := map[string]int{}
	videoAssetByURL := map[string]string{}
	for _, part := range parts {
		switch part.Type {
		case "text":
			if part.AssetID != "" || part.URL != "" {
				return workbenchCompiledPrompt{}, invalidRequest("文本片段不能包含素材或视频地址")
			}
			literalText.WriteString(part.Text)
			compiled.WriteString(part.Text)
		case "asset":
			if part.Text != "" || part.URL != "" || strings.TrimSpace(part.AssetID) == "" {
				return workbenchCompiledPrompt{}, invalidRequest("素材引用片段格式无效")
			}
			reference := refs[part.AssetID]
			var token string
			switch reference.Category {
			case "image":
				result.ImageIDs, counters["image"], indices["image:"+part.AssetID] = appendReference(result.ImageIDs, counters["image"], indices["image:"+part.AssetID], part.AssetID)
				token = workbenchImageToken(indices["image:"+part.AssetID])
			case "audio":
				result.AudioIDs, counters["audio"], indices["audio:"+part.AssetID] = appendReference(result.AudioIDs, counters["audio"], indices["audio:"+part.AssetID], part.AssetID)
				token = workbenchAudioToken(indices["audio:"+part.AssetID])
			case "video":
				url := strings.TrimSpace(reference.URL)
				if url == "" {
					return workbenchCompiledPrompt{}, invalidRequest("参考视频素材缺少公网地址，请重新添加")
				}
				if err := gatewaymedia.ValidateArtifactURL(url); err != nil {
					return workbenchCompiledPrompt{}, invalidRequest("参考视频必须是公网 http(s) 地址")
				}
				key := "video:" + url
				if indices[key] == 0 {
					counters["video"]++
					indices[key] = counters["video"]
					result.VideoURLs = append(result.VideoURLs, url)
				}
				if videoAssetByURL[url] == "" {
					videoAssetByURL[url] = part.AssetID
					result.VideoIDs = append(result.VideoIDs, part.AssetID)
				}
				token = workbenchVideoToken(indices[key])
			default:
				return workbenchCompiledPrompt{}, invalidRequest("提示词引用的素材不在本视频集素材库中")
			}
			compiled.WriteString(token)
		case "video_url":
			if part.Text != "" || part.AssetID != "" {
				return workbenchCompiledPrompt{}, invalidRequest("参考视频片段格式无效")
			}
			url := strings.TrimSpace(part.URL)
			if url == "" {
				return workbenchCompiledPrompt{}, invalidRequest("参考视频地址不能为空")
			}
			if err := gatewaymedia.ValidateArtifactURL(url); err != nil {
				return workbenchCompiledPrompt{}, invalidRequest("参考视频必须是公网 http(s) 地址")
			}
			result.VideoURLs, counters["video"], indices["video:"+url] = appendReference(result.VideoURLs, counters["video"], indices["video:"+url], url)
			compiled.WriteString(workbenchVideoToken(indices["video:"+url]))
		default:
			return workbenchCompiledPrompt{}, invalidRequest("提示词片段类型无效")
		}
	}
	if len(result.ImageIDs) > 0 && reservedWorkbenchImage.MatchString(literalText.String()) {
		return workbenchCompiledPrompt{}, invalidRequest("请使用素材选择器插入引用，避免手写的模型引用编号与所选图片冲突")
	}
	if len(result.AudioIDs) > 0 && reservedWorkbenchAudio.MatchString(literalText.String()) {
		return workbenchCompiledPrompt{}, invalidRequest("请使用素材选择器插入引用，避免手写的模型引用编号与所选音频冲突")
	}
	if len(result.VideoURLs) > 0 && reservedWorkbenchVideo.MatchString(literalText.String()) {
		return workbenchCompiledPrompt{}, invalidRequest("请使用参考视频入口插入引用，避免手写的模型引用编号与所选视频冲突")
	}
	if strings.TrimSpace(literalText.String()) == "" || len([]rune(compiled.String())) > 4000 {
		return workbenchCompiledPrompt{}, invalidRequest("请填写画面描述，编译后的提示词最多 4000 字")
	}
	result.Text = strings.TrimSpace(compiled.String())
	return result, nil
}

// appendReference appends a unique reference and returns its position. The
// counter is advanced only for a new reference.
func appendReference(values []string, counter, existing int, value string) ([]string, int, int) {
	if existing > 0 {
		return values, counter, existing
	}
	values = append(values, value)
	counter++
	return values, counter, counter
}

// workbenchPromptAssetIDs returns the unique asset IDs bound in the prompt.
func workbenchPromptAssetIDs(parts []VideoWorkbenchPromptPart) []string {
	seen := map[string]bool{}
	ids := make([]string, 0, len(parts))
	for _, part := range parts {
		if part.Type == "asset" && !seen[part.AssetID] {
			seen[part.AssetID] = true
			ids = append(ids, part.AssetID)
		}
	}
	return ids
}

// appendLegacyWorkbenchReferences keeps old drafts/candidates usable: when a
// request still carries the pre-token reference lists but the prompt has no
// matching part, append those references at the end so they receive
// @ImageN/@AudioN/@VideoN tokens. New clients bind directly in the prompt.
func appendLegacyWorkbenchReferences(parts []VideoWorkbenchPromptPart, imageIDs, audioIDs, videoURLs []string) []VideoWorkbenchPromptPart {
	bound := map[string]bool{}
	for _, id := range workbenchPromptAssetIDs(parts) {
		bound[id] = true
	}
	boundVideo := map[string]bool{}
	for _, part := range parts {
		if part.Type == "video_url" {
			boundVideo[strings.TrimSpace(part.URL)] = true
		}
	}
	var appended []VideoWorkbenchPromptPart
	for _, id := range append(append([]string{}, imageIDs...), audioIDs...) {
		if id != "" && !bound[id] {
			bound[id] = true
			appended = append(appended, VideoWorkbenchPromptPart{Type: "asset", AssetID: id})
		}
	}
	for _, url := range videoURLs {
		if url = strings.TrimSpace(url); url != "" && !boundVideo[url] {
			boundVideo[url] = true
			appended = append(appended, VideoWorkbenchPromptPart{Type: "video_url", URL: url})
		}
	}
	if len(appended) == 0 {
		return parts
	}
	parts = append(parts, VideoWorkbenchPromptPart{Type: "text", Text: " "})
	for index, part := range appended {
		if index > 0 {
			parts = append(parts, VideoWorkbenchPromptPart{Type: "text", Text: " "})
		}
		parts = append(parts, part)
	}
	return parts
}

func decodeWorkbenchRequest(body []byte, req *videoWorkbenchCreateRequest) error {
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if !json.Valid(body) {
		return &json.SyntaxError{}
	}
	return decoder.Decode(req)
}
