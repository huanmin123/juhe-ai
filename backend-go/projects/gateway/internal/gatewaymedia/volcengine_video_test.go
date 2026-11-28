package gatewaymedia

// volcengine（Seedance）adapter 测试（契约 §9.1 报文，fixture 形态与
// mockupstream volcengineQueryBody 同源派生——Mock 上游按同一契约实现）：
// 视频创建报文构造（prompt→content[].text、input_reference url/base64 双
// 形态直传、size→resolution+ratio 档位换算与词表外 400、seconds→duration
// 数值直传、seed 直传、metadata 合并）、轮询请求构造与产物定位/
// 取消声明、轮询响应归一（queued/running/succeeded/failed、succeeded 缺
// video_url 的协议违约、未知状态 RawStatus、非 2xx）、duration 秒计量抽取
//（2026-10-17 实测回填：succeeded 正值照抽、缺失/0 不猜测、非终态不抽）。
import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// volcengineCreateAcceptedFixture 对齐 mockupstream 创建响应形态
// （media_volcengine_create_ok，受理凭据 = id 字段，status=queued）。
const volcengineCreateAcceptedFixture = `{"id":"cgt-20261004101122abcdef","status":"queued"}`

// volcenginePollRunningFixture 对齐 running 形态。
const volcenginePollRunningFixture = `{"id":"cgt-20261004101122abcdef","status":"running"}`

// volcenginePollSucceededFixture 对齐 succeeded 形态（content.video_url 为
// 绝对下载 URL；duration/usage 为 2026-10-17 真实上游实测回填字段，与
// mockupstream succeeded 轮询响应同源）。
const volcenginePollSucceededFixture = `{"id":"cgt-20261004101122abcdef","status":"succeeded","content":{"video_url":"https://ark.cn-beijing.volces.com/api/v3/contents/generations/tasks/cgt-20261004101122abcdef/content"},"duration":5,"usage":{"completion_tokens":108900,"total_tokens":108900}}`

// volcenginePollFailedFixture 对齐 failed 形态（error{code,message}）。
const volcenginePollFailedFixture = `{"id":"cgt-20261004101122abcdef","status":"failed","error":{"code":"InternalServiceError","message":"video generation failed"}}`

func TestVolcengineVideoAdapterRegistry(t *testing.T) {
	adapter := VideoAdapterForProvider("volcengine")
	if adapter == nil {
		t.Fatal("volcengine（seedance）视频 adapter 应已注册")
	}
	if adapter.Provider() != "volcengine" {
		t.Fatalf("Provider = %q", adapter.Provider())
	}
	if VideoAdapterForProvider(" Volcengine ") == nil {
		t.Fatal("provider_code 归一匹配失败")
	}
}

func TestVolcengineVideoAdapterCapabilities(t *testing.T) {
	caps := VideoAdapterForProvider("volcengine").Capabilities()
	// contents/generations/tasks 请求面（契约 §9.1；官方 API 参考 2026-10-04
	// 核实）：content[].image_url（url/base64 双形态）、duration、seed 原生
	// 支持；negative_prompt/audio（generate_audio 仅 2.0/1.5 pro，M3 目录
	// 1.0 pro 不声明）/n 请求面无对应字段 → 忽略 + 回显。
	if !caps.SupportsInputReference || !caps.SupportsInputImageParts || !caps.SupportsSeconds || !caps.SupportsSeed {
		t.Fatalf("volcengine 应支持 input_reference/seconds/seed: %+v", caps)
	}
	if caps.SupportsNegativePrompt || caps.SupportsN || !caps.SupportsAudio || !caps.SupportsInputAudio || !caps.SupportsReturnLastFrame {
		t.Fatalf("volcengine 能力与已实现映射不一致: %+v", caps)
	}
}

func TestVolcengineVideoAdapterReferenceAudioAndTail(t *testing.T) {
	adapter := volcengineVideoAdapter{}
	audio, tail := false, true
	params := NormalizedVideoParams{
		Model: "doubao-seedance-2-5-260628", Prompt: "海湾", InputMode: "reference",
		Audio: &audio, ReturnLastFrame: &tail,
		InputAudios: []VideoInputAudio{{Role: "reference_audio", URL: "data:audio/wav;base64,AA=="}},
	}
	out, err := adapter.Create(context.Background(), VideoCreateInput{Params: params})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Content []map[string]any `json:"content"`
		Audio   *bool            `json:"generate_audio"`
		Tail    bool             `json:"return_last_frame"`
	}
	if err := json.Unmarshal(out.Body, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Content) != 2 || got.Content[1]["type"] != "audio_url" || got.Content[1]["role"] != "reference_audio" || got.Audio == nil || *got.Audio || !got.Tail {
		t.Fatalf("未正确映射声音和尾帧控制: %s", out.Body)
	}
	ir, err := adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"video","status":"succeeded","content":{"video_url":"https://example.com/video.mp4","last_frame_url":"https://example.com/last.jpg"}}`))
	if err != nil || ir.Artifact.LastFrameURL != "https://example.com/last.jpg" {
		t.Fatalf("未读取尾帧: %+v, %v", ir, err)
	}
}

func TestVolcengineVideoAdapterReferenceVideo(t *testing.T) {
	adapter := volcengineVideoAdapter{}
	output, err := adapter.Create(context.Background(), VideoCreateInput{
		Params: NormalizedVideoParams{
			Model:     "doubao-seedance-2-5-260628",
			Prompt:    "@Image1 与 @Video1 中的人物互动，配音参考 @Audio1",
			InputMode: "reference",
			InputImages: []VideoInputImage{
				{Role: "reference_image", URL: "https://example.test/character.png"},
			},
			InputVideos: []VideoInputVideo{
				{Role: "reference_video", URL: "https://example.test/action.mp4"},
			},
			InputAudios: []VideoInputAudio{
				{Role: "reference_audio", URL: "data:audio/wav;base64,AA=="},
			},
		},
	})
	if err != nil {
		t.Fatalf("reference video create: %v", err)
	}
	var body struct {
		Content []map[string]any `json:"content"`
	}
	if err := json.Unmarshal(output.Body, &body); err != nil {
		t.Fatalf("create body: %v", err)
	}
	if len(body.Content) != 4 {
		t.Fatalf("content 段数 = %d, want 4: %s", len(body.Content), output.Body)
	}
	if body.Content[0]["type"] != "text" || body.Content[0]["text"] != "@Image1 与 @Video1 中的人物互动，配音参考 @Audio1" {
		t.Fatalf("提示词段错误: %v", body.Content[0])
	}
	if body.Content[1]["type"] != "image_url" || body.Content[1]["role"] != "reference_image" {
		t.Fatalf("图片段错误: %v", body.Content[1])
	}
	if body.Content[2]["type"] != "audio_url" || body.Content[2]["role"] != "reference_audio" {
		t.Fatalf("音频段错误: %v", body.Content[2])
	}
	if body.Content[3]["type"] != "video_url" || body.Content[3]["role"] != "reference_video" {
		t.Fatalf("视频段错误: %v", body.Content[3])
	}
	videoURL, _ := body.Content[3]["video_url"].(map[string]any)
	if videoURL["url"] != "https://example.test/action.mp4" {
		t.Fatalf("视频地址错误: %v", body.Content[3])
	}
}

func TestVolcengineVideoAdapterProviderConfirmedCancellation(t *testing.T) {
	got, err := (volcengineVideoAdapter{}).ParsePollResponse(http.StatusOK, []byte(`{"id":"video","status":"cancelled"}`))
	if err != nil || got.Status != JobStatusCancelled || got.Error == nil || got.Error.Code != "provider_cancelled" {
		t.Fatalf("expected confirmed cancellation, got %+v, %v", got, err)
	}
}

func TestVolcengineVideoAdapterCreateInputImages(t *testing.T) {
	adapter := volcengineVideoAdapter{}
	output, err := adapter.Create(context.Background(), VideoCreateInput{
		Params: NormalizedVideoParams{
			Model:  "doubao-seedance-2-0-260128",
			Prompt: "让两张图中的主体自然互动",
			InputImages: []VideoInputImage{
				{Role: "reference_image", URL: "https://example.test/one.png"},
				{Role: "reference_image", URL: "data:image/png;base64,two"},
			},
		},
	})
	if err != nil {
		t.Fatalf("input_images create: %v", err)
	}
	var body struct {
		Content []map[string]any `json:"content"`
	}
	if err := json.Unmarshal(output.Body, &body); err != nil {
		t.Fatalf("create body: %v", err)
	}
	if len(body.Content) != 3 {
		t.Fatalf("content 段数 = %d, want 3: %s", len(body.Content), output.Body)
	}
	if body.Content[0]["type"] != "text" || body.Content[0]["text"] != "让两张图中的主体自然互动" {
		t.Fatalf("文本段顺序错误: %v", body.Content[0])
	}
	for index, want := range []string{"https://example.test/one.png", "data:image/png;base64,two"} {
		part := body.Content[index+1]
		if part["type"] != "image_url" || part["role"] != "reference_image" {
			t.Fatalf("image part[%d] 结构错误: %v", index, part)
		}
		imageURL, _ := part["image_url"].(map[string]any)
		if imageURL == nil || imageURL["url"] != want {
			t.Fatalf("image part[%d] url = %#v, want %q", index, part["image_url"], want)
		}
	}

	if _, err := adapter.Create(context.Background(), VideoCreateInput{Params: NormalizedVideoParams{
		Model:       "doubao-seedance-2-0-unknown",
		InputImages: []VideoInputImage{{Role: "reference_image", URL: "https://example.test/a.png"}},
	}}); !errors.Is(err, ErrParamUnsupported) {
		t.Fatalf("未知 Seedance 型号应拒绝: %v", err)
	}
	if _, err := adapter.Create(context.Background(), VideoCreateInput{Params: NormalizedVideoParams{
		Model:       "doubao-seedance-2-0-260128",
		InputImages: make([]VideoInputImage, 10),
	}}); !errors.Is(err, ErrParamUnsupported) {
		t.Fatalf("Seedance 2.0 超过 9 张应拒绝: %v", err)
	}
}

func TestVolcengineVideoAdapterArtifactAndCancelDeclarations(t *testing.T) {
	volcengine := VideoAdapterForProvider("volcengine")
	if !volcengine.ContentFromArtifact() {
		t.Fatal("volcengine 产物定位应为绝对 Artifact.ContentURL（content.video_url）")
	}
	// 契约 §9.1 回填面无取消端点（M3 裁决）→ 链上层本地收敛。
	if volcengine.SupportsCancel() {
		t.Fatal("volcengine §9.1 面无上游取消端点，SupportsCancel 应为 false")
	}
}

func TestVolcengineVideoAdapterCreate(t *testing.T) {
	adapter := volcengineVideoAdapter{}
	seconds := 5.0
	seed := int64(42)
	reference := "data:image/png;base64,aGVsbG8="
	output, err := adapter.Create(context.Background(), VideoCreateInput{
		Params: NormalizedVideoParams{
			Model:          "doubao-seedance-1-0-pro-250528",
			Prompt:         "一只猫在弹钢琴",
			Seconds:        &seconds,
			Size:           "1280x720",
			Seed:           &seed,
			InputReference: &reference,
		},
		Metadata: map[string]any{
			"camera_fixed": true,
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// 动机（v2 直拼契约）：opPath 不含版本段，/api/v3 由 base_url 版本根承载。
	if output.Method != http.MethodPost || output.Path != "/contents/generations/tasks" {
		t.Fatalf("create 出站形态 = %s %s, want POST /contents/generations/tasks", output.Method, output.Path)
	}
	var body struct {
		Model       string           `json:"model"`
		Content     []map[string]any `json:"content"`
		Resolution  string           `json:"resolution"`
		Ratio       string           `json:"ratio"`
		Duration    float64          `json:"duration"`
		Seed        float64          `json:"seed"`
		CameraFixed bool             `json:"camera_fixed"`
	}
	if err := json.Unmarshal(output.Body, &body); err != nil {
		t.Fatalf("create body: %v", err)
	}
	if body.Model != "doubao-seedance-1-0-pro-250528" {
		t.Fatalf("model = %q", body.Model)
	}
	// prompt → content[0] text 段；input_reference（data URL）→ content[1]
	// image_url 段，字符串直传不剥离 base64 载荷（官方双形态，契约 §9.1）。
	if len(body.Content) != 2 {
		t.Fatalf("content 段数 = %d, want 2（text + image_url）: %s", len(body.Content), output.Body)
	}
	if body.Content[0]["type"] != "text" || body.Content[0]["text"] != "一只猫在弹钢琴" {
		t.Fatalf("content[0] 文本段错误: %v", body.Content[0])
	}
	if body.Content[1]["type"] != "image_url" {
		t.Fatalf("content[1] 类型错误: %v", body.Content[1])
	}
	imageURL, _ := body.Content[1]["image_url"].(map[string]any)
	if imageURL == nil || imageURL["url"] != reference {
		t.Fatalf("content[1].image_url.url = %#v, want 原样直传 data URL", body.Content[1]["image_url"])
	}
	// size 1280x720 → resolution 720p + ratio 16:9（短边档 + 约分精确匹配）。
	if body.Resolution != "720p" || body.Ratio != "16:9" {
		t.Fatalf("size 换算 = %s/%s, want 720p/16:9", body.Resolution, body.Ratio)
	}
	// seconds → duration 数值直传；seed 整数直传。
	if body.Duration != 5 {
		t.Fatalf("duration = %v, want 5", body.Duration)
	}
	if body.Seed != 42 {
		t.Fatalf("seed = %v, want 42", body.Seed)
	}
	// provider_options 命中 volcengine 的子对象 deep-merge。
	if !body.CameraFixed {
		t.Fatalf("camera_fixed 未合并: %s", output.Body)
	}
}

func TestVolcengineVideoAdapterCreatePortraitSizeAndURLReference(t *testing.T) {
	adapter := volcengineVideoAdapter{}
	reference := "https://example.com/frame.png"
	output, err := adapter.Create(context.Background(), VideoCreateInput{
		Params: NormalizedVideoParams{
			Model:          "doubao-seedance-1-0-pro-250528",
			Prompt:         "竖屏海浪",
			Size:           "1080x1920",
			InputReference: &reference,
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var body struct {
		Content    []map[string]any `json:"content"`
		Resolution string           `json:"resolution"`
		Ratio      string           `json:"ratio"`
	}
	if err := json.Unmarshal(output.Body, &body); err != nil {
		t.Fatalf("create body: %v", err)
	}
	// 竖屏 1080x1920 → 1080p + 9:16；url 形态 input_reference 同样直传
	//（官方支持公网 URL，与 minimax 仅 base64 的裁决不同）。
	if body.Resolution != "1080p" || body.Ratio != "9:16" {
		t.Fatalf("竖屏 size 换算 = %s/%s, want 1080p/9:16", body.Resolution, body.Ratio)
	}
	if len(body.Content) != 2 {
		t.Fatalf("content 段数 = %d, want 2", len(body.Content))
	}
	imageURL, _ := body.Content[1]["image_url"].(map[string]any)
	if imageURL == nil || imageURL["url"] != reference {
		t.Fatalf("content[1].image_url.url = %#v, want 原样直传公网 URL", body.Content[1]["image_url"])
	}
}

func TestVolcengineVideoAdapterCreateSizeRatioOutOfVocabulary(t *testing.T) {
	adapter := volcengineVideoAdapter{}
	// 词表外宽高比（约分后不等于 16:9/9:16/1:1/4:3/3:4/21:9）→ 参数类 400
	//（契约 §2.4 规则 2：不近似贴合，不猜测）。
	for _, size := range []string{"1279x720", "1000x1000x1"} {
		if _, err := adapter.Create(context.Background(), VideoCreateInput{
			Params: NormalizedVideoParams{Model: "doubao-seedance-1-0-pro-250528", Prompt: "p", Size: size},
		}); err == nil {
			t.Fatalf("size %s 应拒绝", size)
		}
	}
	if _, err := adapter.Create(context.Background(), VideoCreateInput{
		Params: NormalizedVideoParams{Model: "doubao-seedance-1-0-pro-250528", Prompt: "p", Size: "1279x720"},
	}); !errors.Is(err, ErrParamUnsupported) {
		t.Fatalf("词表外 ratio 应为 ErrParamUnsupported: %v", err)
	}
}

func TestVolcengineVideoAdapterAdaptiveResolution(t *testing.T) {
	adapter := volcengineVideoAdapter{}
	params := NormalizedVideoParams{Model: "doubao-seedance-2-5-260628", Prompt: "test", Resolution: "1080p"}
	output, err := adapter.Create(context.Background(), VideoCreateInput{Params: params})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(output.Body, &body); err != nil {
		t.Fatal(err)
	}
	if string(body["resolution"]) != `"1080p"` || string(body["ratio"]) != `"adaptive"` || body["generate_audio"] != nil {
		t.Fatalf("expected selected resolution and adaptive ratio with provider default audio; body = %s", output.Body)
	}
	if _, tier := adapter.EffectiveVideoMetering(params); tier != "1080p" {
		t.Fatalf("effective metering resolution = %q", tier)
	}
}

func TestVolcengineVideoAdapterPollRequest(t *testing.T) {
	method, path, body := VideoAdapterForProvider("volcengine").BuildPollRequest("cgt-20261004101122abcdef")
	// 动机（v2 直拼契约）：opPath 不含版本段，/api/v3 由 base_url 版本根承载。
	if method != http.MethodGet || path != "/contents/generations/tasks/cgt-20261004101122abcdef" {
		t.Fatalf("poll 出站形态 = %s %s", method, path)
	}
	if body != nil {
		t.Fatalf("poll 不得携带请求体: %s", body)
	}
}

func TestVolcengineVideoAdapterParsePollResponse(t *testing.T) {
	adapter := volcengineVideoAdapter{}

	// 创建响应：受理凭据确立，status=queued → queued。
	ir, err := adapter.ParsePollResponse(http.StatusOK, []byte(volcengineCreateAcceptedFixture))
	if err != nil {
		t.Fatalf("create parse: %v", err)
	}
	if ir.UpstreamJobID != "cgt-20261004101122abcdef" || ir.Status != JobStatusQueued {
		t.Fatalf("create parse = %s/%s, want cgt-.../queued", ir.UpstreamJobID, ir.Status)
	}

	// running → in_progress。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(volcenginePollRunningFixture))
	if err != nil {
		t.Fatalf("running parse: %v", err)
	}
	if ir.Status != JobStatusInProgress {
		t.Fatalf("running parse status = %s, want in_progress", ir.Status)
	}

	// succeeded → completed，content.video_url 冻结进 Artifact.ContentURL；
	// duration=5（2026-10-17 实测回填字段）正值 → OutputVideoSeconds 指针
	// 非 nil 且值为 5（usage_source=upstream）。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(volcenginePollSucceededFixture))
	if err != nil {
		t.Fatalf("succeeded parse: %v", err)
	}
	if ir.Status != JobStatusCompleted ||
		ir.Artifact.ContentURL != "https://ark.cn-beijing.volces.com/api/v3/contents/generations/tasks/cgt-20261004101122abcdef/content" {
		t.Fatalf("succeeded parse = %s/%s", ir.Status, ir.Artifact.ContentURL)
	}
	if ir.Usage.OutputVideoSeconds == nil || *ir.Usage.OutputVideoSeconds != 5 {
		t.Fatalf("succeeded duration 抽秒 = %#v, want *5（usage_source=upstream）", ir.Usage.OutputVideoSeconds)
	}

	// failed → failed，错误摘要取 error{code,message}。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(volcenginePollFailedFixture))
	if err != nil {
		t.Fatalf("failed parse: %v", err)
	}
	if ir.Status != JobStatusFailed || ir.Error == nil ||
		ir.Error.Code != "InternalServiceError" || ir.Error.Message != "video generation failed" {
		t.Fatalf("failed parse = %s/%+v", ir.Status, ir.Error)
	}

	// failed 但 error 对象缺席：以 status 原值兜底，不丢弃终态。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-x","status":"failed"}`))
	if err != nil {
		t.Fatalf("failed-without-error parse: %v", err)
	}
	if ir.Status != JobStatusFailed || ir.Error == nil || ir.Error.Code != "failed" {
		t.Fatalf("failed 无 error 兜底错误: %s/%+v", ir.Status, ir.Error)
	}

	// succeeded 缺 video_url：协议违约报错。
	if _, err = adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-x","status":"succeeded"}`)); err == nil {
		t.Fatal("succeeded 缺 video_url 应报错（不猜测产物可达性）")
	}

	// 缺受理凭据：协议违约报错。
	if _, err = adapter.ParsePollResponse(http.StatusOK, []byte(`{"status":"running"}`)); err == nil {
		t.Fatal("缺 id 应报错")
	}

	// 未知状态 → in_progress + RawStatus（不猜测失败；官方回调面另有
	// expired 等词，§9.1 轮询面未回填，按契约 §2.6 归一规则处理）。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-x","status":"expired"}`))
	if err != nil {
		t.Fatalf("unknown status parse: %v", err)
	}
	if ir.Status != JobStatusInProgress || ir.RawStatus != "expired" {
		t.Fatalf("unknown status = %s/%s, want in_progress/expired", ir.Status, ir.RawStatus)
	}

	// 非 2xx → UpstreamStatusError（链上层区分 404 收敛与 5xx 故障）。
	var statusErr *UpstreamStatusError
	_, err = adapter.ParsePollResponse(http.StatusInternalServerError, []byte(`{}`))
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusInternalServerError {
		t.Fatalf("非 2xx 应为 UpstreamStatusError: %v", err)
	}
	// 未知形态防御：succeeded 带 video_url 空白串同样拒绝。
	if _, err = adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-x","status":"succeeded","content":{"video_url":"  "}}`)); err == nil || !strings.Contains(err.Error(), "video_url") {
		t.Fatalf("空白 video_url 应报协议违约: %v", err)
	}
}

// TestVolcengineVideoAdapterParsePollResponseDurationSeconds 覆盖 duration 秒
// 计量抽取的边界路径（2026-10-17 实测回填批）：仅 succeeded 终态抽正值；
// 缺失/0 不猜测（保持 nil，链上按契约 §2.8 兜底）；queued/running/failed
// 非 completed 终态即使携带 duration 也不抽。
func TestVolcengineVideoAdapterParsePollResponseDurationSeconds(t *testing.T) {
	adapter := volcengineVideoAdapter{}

	// succeeded 无 duration：OutputVideoSeconds 保持 nil（不猜测）。
	ir, err := adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-x","status":"succeeded","content":{"video_url":"https://example.invalid/v.mp4"}}`))
	if err != nil {
		t.Fatalf("succeeded 无 duration parse: %v", err)
	}
	if ir.Usage.OutputVideoSeconds != nil {
		t.Fatalf("succeeded 无 duration 应保持 nil: %#v", ir.Usage.OutputVideoSeconds)
	}

	// succeeded duration=0：同样保持 nil（0 值不构成计量）。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-x","status":"succeeded","content":{"video_url":"https://example.invalid/v.mp4"},"duration":0}`))
	if err != nil {
		t.Fatalf("succeeded duration=0 parse: %v", err)
	}
	if ir.Usage.OutputVideoSeconds != nil {
		t.Fatalf("succeeded duration=0 应保持 nil: %#v", ir.Usage.OutputVideoSeconds)
	}

	// succeeded duration 负值：与 0 同分支（>0 才构成计量），保持 nil。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-x","status":"succeeded","content":{"video_url":"https://example.invalid/v.mp4"},"duration":-1}`))
	if err != nil {
		t.Fatalf("succeeded duration=-1 parse: %v", err)
	}
	if ir.Usage.OutputVideoSeconds != nil {
		t.Fatalf("succeeded duration=-1 应保持 nil: %#v", ir.Usage.OutputVideoSeconds)
	}

	// running（in_progress 非终态）带 duration：不抽。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-x","status":"running","duration":5}`))
	if err != nil {
		t.Fatalf("running 带 duration parse: %v", err)
	}
	if ir.Status != JobStatusInProgress || ir.Usage.OutputVideoSeconds != nil {
		t.Fatalf("running 带 duration 不应抽秒: %s/%#v", ir.Status, ir.Usage.OutputVideoSeconds)
	}

	// queued 带 duration：不抽。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-x","status":"queued","duration":5}`))
	if err != nil {
		t.Fatalf("queued 带 duration parse: %v", err)
	}
	if ir.Status != JobStatusQueued || ir.Usage.OutputVideoSeconds != nil {
		t.Fatalf("queued 带 duration 不应抽秒: %s/%#v", ir.Status, ir.Usage.OutputVideoSeconds)
	}

	// failed（failed 终态）带 duration：不抽（失败任务不虚计）。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-x","status":"failed","duration":5,"error":{"code":"InternalServiceError","message":"boom"}}`))
	if err != nil {
		t.Fatalf("failed 带 duration parse: %v", err)
	}
	if ir.Status != JobStatusFailed || ir.Usage.OutputVideoSeconds != nil {
		t.Fatalf("failed 带 duration 不应抽秒: %s/%#v", ir.Status, ir.Usage.OutputVideoSeconds)
	}
}

// TestVolcengineVideoAdapterParsePollResponse3DFileURL 钉住同任务族 3D 生成
// 的产物解析（2026-10-17 3D 承接批）：seed3d 系 succeeded 产物落
// content.file_url（.zip 3D 资产，官方查询 API 文档形态），adapter 先 video
// 后 file 兜底；3D 终态无 duration → OutputVideoSeconds 保持 nil 不猜测。
func TestVolcengineVideoAdapterParsePollResponse3DFileURL(t *testing.T) {
	adapter := volcengineVideoAdapter{}
	ir, err := adapter.ParsePollResponse(http.StatusOK, []byte(
		`{"id":"cgt-3d-1","status":"succeeded","content":{"file_url":"https://example.com/3d.zip"},"usage":{"completion_tokens":4096,"total_tokens":4096}}`))
	if err != nil {
		t.Fatalf("3d succeeded parse: %v", err)
	}
	if ir.Status != JobStatusCompleted || ir.Artifact.ContentURL != "https://example.com/3d.zip" {
		t.Fatalf("3d parse = %s/%s", ir.Status, ir.Artifact.ContentURL)
	}
	if ir.Usage.OutputVideoSeconds != nil {
		t.Fatalf("3d 无 duration 应保持 nil，got %#v", ir.Usage.OutputVideoSeconds)
	}

	// video_url 与 file_url 同场时 video 优先（既有视频形态零变化）。
	ir, err = adapter.ParsePollResponse(http.StatusOK, []byte(
		`{"id":"cgt-3d-2","status":"succeeded","content":{"video_url":"https://example.com/a.mp4","file_url":"https://example.com/a.zip"}}`))
	if err != nil {
		t.Fatalf("dual url parse: %v", err)
	}
	if ir.Artifact.ContentURL != "https://example.com/a.mp4" {
		t.Fatalf("dual url = %s, want video_url 优先", ir.Artifact.ContentURL)
	}

	// 双字段均缺席：协议违约报错（不猜测产物可达性）。
	if _, err := adapter.ParsePollResponse(http.StatusOK, []byte(`{"id":"cgt-3d-3","status":"succeeded","content":{}}`)); err == nil {
		t.Fatalf("双字段缺席应报错")
	}
}
