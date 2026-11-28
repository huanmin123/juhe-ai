package main

// G20 phase-2 composition-root adapter: the gatewaydispatch.ProviderDriver
// port (providers/drivers/registry.ts consumed surface) over the protocol
// packages gatewayproto/gatewayopenai/gatewayanthropic/gatewaygemini.
//
// Node authority: providers/drivers/registry.ts prepareGatewayUpstreamAccount
// / buildGatewayUpstreamUrlsForAccount / buildGatewayUpstreamRequestParts /
// accountSupportsGatewayRequest / gatewayRequestCapabilityMismatchReason.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayanthropic"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaybody"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaygemini"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaymedia"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayopenai"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrerank"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	pricing "github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
	"github.com/huanminabc/juhe-ai/backend-go-platform/openaicompatcore"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamenvelope"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamidentity"
)

// Protocol codes mirrored from the protocol packages (the preauth re-exports
// the openai/gemini constants; anthropic carries its own).
const (
	driverProtocolOpenAI    = gatewayopenai.ProtocolCode
	driverProtocolAnthropic = gatewayanthropic.ProtocolCode
	driverProtocolGemini    = gatewaygemini.ProtocolCode
)

// chainProviderDriver implements gatewaydispatch.ProviderDriver.
type chainProviderDriver struct {
	// protocol registry for path/profile-based driver selection (openai is
	// registered; anthropic/gemini expose route helpers rather than the full
	// G01 driver surface and are handled through their URL builders below).
	openai *gatewayopenai.Driver
	// bodyParser materializes the parsed JSON object once per request so the
	// dispatch loop stops re-parsing the full body per candidate attempt
	// (nil keeps the per-attempt driver-side parse fallback).
	bodyParser *gatewaybody.JSONParser
	// gptRequestOverrideRuntime 承载 gpt 账户请求覆盖的显式端口（T15 收敛，
	// 取代 gatewayoauthcodex 进程级全局目录端口/候选展开器与 Set* 挂载）：
	// 目录端口 + 候选展开器随每次能力解析/覆盖应用调用显式传入。零值等价
	// 未接线（能力解析缺席，覆盖惰性）。
	gptRequestOverrideRuntime gatewaydispatch.GptRequestOverrideRuntime
}

func newChainProviderDriver() *chainProviderDriver {
	// D-151（BUG-0175）：gpt 账户请求覆盖运行时随本构造器装配；OAuth 路径的
	// 覆盖应用 hook（ApplyGptAccountRequestOverridesBody）由 codex 分支经
	// OpenAIOAuthCodexRequestOptions 显式传入，能力解析端口装在
	// gptRequestOverrideRuntime（T15 显式传参，无进程级全局挂载）。
	return &chainProviderDriver{openai: gatewayopenai.NewDriver()}
}

// newChainProviderDriverWithCache wires the runtime-cache-backed provider model
// catalog into the D-151 capability resolution and the shared bounded body
// parser into the once-per-request body materialization.
func newChainProviderDriverWithCache(cache *gatewayruntimecache.Service, bodyParser *gatewaybody.JSONParser) *chainProviderDriver {
	driver := newChainProviderDriver()
	if cache != nil {
		// D-151 P0 接线（组合根缺口收口）：能力解析端口
		// ResolveGptRequestOverrideModelCapabilities 读的是 driver 显式携带的
		// GptRequestOverrideRuntime；runtime 为零值（未装配）时能力解析恒
		// nil → ResolveEffectiveOverrides 无降级候选 → 管理面配置的
		// service_tier / reasoning_effort 覆盖在运行面整段惰性（oauth codex
		// 分支与 api-key 覆盖应用两处消费点同盲）。
		//
		// 数据源选 runtimecache 而非每次直查 SQL：端口在每请求构建上游请求时
		// 调用，runtimecache 的 provider 目录读缓存（24h TTL + Bus 失效 +
		// singleflight，chain_runtime.go 组合根单实例，键
		// v3:providerCode:systemAccountID:inactive:unpriced）命中即零 SQL——
		// 等价 Node listCachedProviderModelCatalogAsync 的 cached 语义。
		driver.gptRequestOverrideRuntime = gatewaydispatch.GptRequestOverrideRuntime{
			Catalog:         chainGptRequestOverrideModelCatalog{cache: cache},
			ModelCandidates: chainGptRequestOverrideModelCandidates,
		}
	}
	driver.bodyParser = bodyParser
	return driver
}

// materializedParsedJSONObjectBody prefers the request-scoped parse cache and
// materializes once through the shared bounded parser on first need; the map
// result is then cached on the gateway body request, so every candidate
// attempt reuses one parse instead of re-Unmarshal-ing the full raw body.
// nil means "not a materializable JSON object" and keeps the driver-side
// per-attempt parseJSONBodyBytes fallback exactly as before.
func (d *chainProviderDriver) materializedParsedJSONObjectBody(req *gatewaypreauth.GatewayRequest) map[string]any {
	return req.MaterializedParsedJSONObjectBody(d.bodyParser)
}

// chainGptRequestOverrideModelCatalog adapts *gatewayruntimecache.Service to
// gatewaydispatch.GptRequestOverrideModelCatalog (Node
// listCachedProviderModelCatalogAsync includeUnpriced: true).
type chainGptRequestOverrideModelCatalog struct {
	cache *gatewayruntimecache.Service
}

func (a chainGptRequestOverrideModelCatalog) ListGptRequestOverrideModelCatalog(ctx context.Context, providerCode, systemAccountID string, includeUnpriced bool) ([]gatewaydispatch.GptRequestOverrideModelCatalogItem, error) {
	items, err := a.cache.ListCachedProviderModelCatalogAsync(ctx, gatewayruntimecache.ModelCatalogListOptions{
		ProviderCode:    providerCode,
		IncludeUnpriced: includeUnpriced,
	})
	if err != nil {
		return nil, err
	}
	return chainGptRequestOverrideCatalogItemsOf(items), nil
}

// chainGptRequestOverrideCatalogItemsOf projects runtime-cache catalog rows
// onto the override capability rows: active rows only, the three fields the
// capability resolver consumes (Node listCachedProviderModelCatalogAsync 行
// 投影；includeUnpriced 已在 cache 读取参数层生效，这里不再过滤定价)。
func chainGptRequestOverrideCatalogItemsOf(items []gatewayruntimecache.ProviderModelCatalogItem) []gatewaydispatch.GptRequestOverrideModelCatalogItem {
	out := make([]gatewaydispatch.GptRequestOverrideModelCatalogItem, 0, len(items))
	for _, item := range items {
		if item.Status != "active" {
			continue
		}
		out = append(out, gatewaydispatch.GptRequestOverrideModelCatalogItem{
			Model:                     item.Model,
			SupportedServiceTiers:     item.SupportedServiceTiers,
			SupportedReasoningEfforts: item.SupportedReasoningEfforts,
		})
	}
	return out
}

// chainGptRequestOverrideModelCandidates 把覆盖能力解析的候选展开委托给
// pricing 的唯一事实源（T18 收敛：删除组合根逐字镜像的 11 条前缀规则与日期
// 正则；gpt 之外的 vendor 行为保持原契约）。
func chainGptRequestOverrideModelCandidates(providerCode, model string) []string {
	return pricing.ModelCandidatesForRequestOverride(providerCode, model)
}

// PrepareGatewayUpstreamAccount mirrors prepareGatewayUpstreamAccount. The
// api-key rotation halves of the Node prepare live on the engine
// (SelectAccountApiKeyForDispatch) and the codex OAuth request-parts halves
// run in BuildGatewayUpstreamRequestParts, so the registry-level prepare is
// the identity pass-through over the already-hydrated secret.
func (d *chainProviderDriver) PrepareGatewayUpstreamAccount(_ context.Context, account gatewaydispatch.AccountCandidate) (gatewaydispatch.AccountCandidate, error) {
	return account, nil
}

// BuildGatewayUpstreamURLsForAccount mirrors buildGatewayUpstreamUrlsForAccount:
// per-protocol URL construction with the account base URL.
func (d *chainProviderDriver) BuildGatewayUpstreamURLsForAccount(_ context.Context, account gatewaydispatch.AccountCandidate, req *gatewaypreauth.GatewayRequest) ([]string, error) {
	if req == nil || req.HTTP == nil || account.BaseURL == "" {
		return nil, fmt.Errorf("构建上游地址缺少请求或账户 baseUrl：%s", account.ID)
	}
	switch normalizeProtocol(account.ProtocolCode) {
	case driverProtocolAnthropic:
		urls := gatewayanthropic.BuildUpstreamURLsForAccount(gatewayanthropic.UpstreamAccount{
			Type:    account.Type,
			BaseURL: account.BaseURL,
		}, req.HTTP)
		if len(urls) == 0 {
			return nil, fmt.Errorf("账户 %s 不支持当前 Anthropic 请求路径", account.ID)
		}
		return urls, nil
	case driverProtocolGemini:
		// M1 同步音频（音频设计 §5/契约 §5.1）：gemini 账户的 speech 请求由
		// gatewaymedia 注册表的 gemini TTS adapter 承载（URL/body 改写 +
		// 响应转换），不进入原生路由 helper；模型直达（映射面 M1 不介入）。
		if adapter, ir, ok, speechErr := d.geminiSpeechRequest(req, account); speechErr != nil {
			return nil, speechErr
		} else if ok {
			path, _, err := adapter.BuildRequest(ir)
			if err != nil {
				return nil, geminiSpeechAdapterBoundaryError(err)
			}
			url, urlErr := gatewaygemini.BuildUpstreamURL(account.BaseURL, path, false)
			if urlErr != nil {
				return nil, urlErr
			}
			return []string{url}, nil
		}
		// M3 视频（契约 §5.2）：gemini 账户的视频创建经 veo adapter 构造
		// predictLongRunning 报文，URL 与 M1 speech 同走 gemini 归一（/v1beta
		// 前缀 + base 去重），不进原生路由 helper。
		if videoPlan, videoErr := d.videoCreateRequest(req, account); videoPlan != nil {
			url, urlErr := gatewaygemini.BuildUpstreamURL(account.BaseURL, videoPlan.createRequest.Path, false)
			if urlErr != nil {
				return nil, urlErr
			}
			return []string{url}, nil
		} else if videoErr != nil {
			return nil, videoErr
		}
		// Code Assist / Google One OAuth 运行时恒定走 /v1internal 流式包装端点
		//（对齐 Node gemini/driver.ts:123-125 buildUpstreamUrls）；其余原生
		// 请求维持 gemini 路由 helper 的 URL 构建。
		if geminiAccountUsesCodeAssistRuntime(account) {
			if !isGeminiCodeAssistGenerationRequest(req) {
				return nil, fmt.Errorf("账户 %s 不支持当前 Gemini 请求路径", account.ID)
			}
			return []string{geminiCodeAssistUpstreamURL(account.BaseURL)}, nil
		}
		// B-4 model-mapped 桥（Node gemini/driver.ts:126-128
		// buildUpstreamUrls）：解析到 gemini 目标 model mapping 的请求把
		// 路径重写为 /v1beta/models/<upstreamModel>:<action>[?alt=sse]，
		// 客户端路径（/v1/chat/completions、/v1/responses、/v1/messages）
		// 不进入原生路由 helper。
		if mapping := chainBridgeResponseMappingOf(req, account); mapping != nil {
			if upstream := openaicompatcore.NormalizeEndpointFamily(mapping.UpstreamEndpointFamily); upstream == openaicompatcore.FamilyGeminiGenerateContent || upstream == openaicompatcore.FamilyGeminiStreamGenerate {
				url, urlErr := geminiModelMappedUpstreamURL(account.BaseURL, req, mapping.UpstreamModel)
				if urlErr != nil {
					return nil, urlErr
				}
				return []string{url}, nil
			}
		}
		urls := gatewaygemini.BuildUpstreamURLsForAccount(gatewaygemini.UpstreamAccount{
			ID:      account.ID,
			Type:    account.Type,
			BaseURL: account.BaseURL,
		}, req.HTTP, gatewaypreauth.IsGatewayModelsRequest(req))
		if len(urls) == 0 {
			return nil, fmt.Errorf("账户 %s 不支持当前 Gemini 请求路径", account.ID)
		}
		return urls, nil
	default:
		// M2 视频创建（媒体设计 §5）：视频请求出站报文经 gatewaymedia 注册表
		// adapter 构造（URL 与 body 同源 adapter.Create），与 M1 gemini speech
		// adapter 同模式短路返回；不进通用映射/改写链（统一参数规范在归一层
		// 完成，不透传厂商参数面）。v2 直拼契约（R1/R2）：adapter 出站 opPath
		// 不含版本段——glm（M3 cogvideo adapter，/api/paas/v4 服务根）、
		// volcengine（M3 seedance adapter，契约 §9.1，/api/v3 服务根）由账户
		// base_url 版本根承载，qwen（M3 万相 adapter，契约 §10.1）/api/v1 域
		// opPath 自带全路径（双根特例 base=origin）——全部经共享 upstreamenvelope.
		// JoinUpstreamURL 统一直拼，不再有厂商服务根归一分支。
		if videoPlan, videoErr := d.videoCreateRequest(req, account); videoPlan != nil {
			var upstreamURL string
			var urlErr error
			if chainNormalizeProviderToken(account.VendorCode) == "qwen" {
				// qwen 全路径 opPath（万相，T221）：base 尾部服务根先剥一次再拼。
				upstreamURL, urlErr = chainQwenJoinUpstreamURL(account.BaseURL, videoPlan.createRequest.Path)
			} else {
				upstreamURL, urlErr = upstreamenvelope.JoinUpstreamURL(account.BaseURL, videoPlan.createRequest.Path)
			}
			if urlErr != nil {
				return nil, urlErr
			}
			return []string{upstreamURL}, nil
		} else if videoErr != nil {
			return nil, videoErr
		}
		// M3f 长音频任务创建（POST /v1/audio/jobs）：qwen 账户（paraformer，
		// 契约 §10.2）出站 opPath 自带 /api/v1 全路径（双根特例 base=origin），
		// 经 upstreamenvelope.JoinUpstreamURL 直拼；volcengine 账户（录音文件识别 2.0，契约
		// §9.2 长转写臂）host
		// 恒 openspeech 语音服务域且 speech_token 凭据在 URL 层先验（同 TTS
		// 凭据特例先验形态——缺凭据是确定性配置缺位，400 显式失败）；其余无
		// 长转写 adapter 的 provider 在 audioJobCreateRequest 内显式失败（能力
		// 缺失不静默回退）。
		if audioPlan, audioErr := d.audioJobCreateRequest(req, account); audioPlan != nil {
			switch chainAudioJobAdapterKeyOfProvider(account.VendorCode) {
			case "qwen":
				// qwen 全路径 opPath（paraformer，T221）：base 尾部服务根先剥一次再拼。
				upstreamURL, urlErr := chainQwenJoinUpstreamURL(account.BaseURL, audioPlan.createRequest.Path)
				if urlErr != nil {
					return nil, urlErr
				}
				return []string{upstreamURL}, nil
			case "volcengine":
				if _, credErr := chainVolcengineSpeechCredentials(account); credErr != nil {
					return nil, credErr
				}
				return []string{chainVolcengineASRUpstreamURL(audioPlan.createRequest.Path)}, nil
			}
			openaiURL, urlErr := gatewayopenai.BuildUpstreamURL(account.BaseURL, audioPlan.createRequest.Path)
			if urlErr != nil {
				return nil, urlErr
			}
			return []string{openaiURL}, nil
		} else if audioErr != nil {
			return nil, audioErr
		}
		// 火山 openspeech 同步转写（2026-11-20 真实上游实测批）：对外
		// /v1/audio/transcriptions 的 multipart 文件由 sync adapter 转 base64
		// 直传 /api/v3/auc/bigmodel/recognize/flash；host 与长转写/TTS 同属
		// openspeech 语音服务域，仍走独立域根特例。仅登记了
		// audio_transcription_json 的 openspeech 账户进入本分支；ark 账户
		// 未声明该 mode，不会命中。
		if endpoint, endpointOK := gatewaymedia.AudioEndpointPath(req.PathAndQuery()); endpointOK &&
			endpoint == "/audio/transcriptions" &&
			chainNormalizeProviderToken(account.VendorCode) == "volcengine" &&
			containsTrimmedString(account.SupportedEndpointModes, "audio_transcription_json") {
			if _, credErr := chainVolcengineSpeechCredentials(account); credErr != nil {
				return nil, credErr
			}
			return []string{chainVolcengineASRUpstreamURL(gatewaymedia.VolcASRSyncPath)}, nil
		}
		// M6 同步音频（契约 §7.2）：glm 账户的 speech/transcriptions 请求走
		// openai 透传（报文零改写，metadata 在 prepared parts 分支只新增合并），URL 按 v2 直拼（官方 audio/speech|transcriptions
		// 端点；opPath /audio/... 不含版本段，/api/paas/v4 通用根由账户
		// base_url 版本根承载——glmSpeechUpstreamPathOf 同规）。
		if chainNormalizeProviderToken(account.VendorCode) == "glm" {
			if glmPath, ok := glmSpeechUpstreamPathOf(req); ok {
				upstreamURL, urlErr := upstreamenvelope.JoinUpstreamURL(account.BaseURL, glmPath)
				if urlErr != nil {
					return nil, urlErr
				}
				return []string{upstreamURL}, nil
			}
		}
		// M6 同步音频（契约 §9.2；2026-10-17 迁移批 /api/v3/tts/create 面）：
		// volcengine 账户的 speech 请求由 gatewaymedia 注册表的火山 TTS
		// adapter 承载（body 改写 + 响应 base64 解码转换）。URL 构造特例：
		// host 恒 openspeech.bytedance.com（语音服务域，与账户 ark base_url
		// 无关），凭据是新版语音控制台 API Key 单值（speech_token）——缺失
		// 即无 audio_speech 能力，显式失败不静默回退（沿 videoCreateRequest
		// 能力缺失语义）。
		if adapter, ir, ok, speechErr := d.volcengineSpeechRequest(req, account); speechErr != nil {
			return nil, speechErr
		} else if ok {
			if _, credErr := chainVolcengineSpeechCredentials(account); credErr != nil {
				return nil, credErr
			}
			path, _, err := adapter.BuildRequest(ir)
			if err != nil {
				return nil, geminiSpeechAdapterBoundaryError(err)
			}
			return []string{chainVolcengineSpeechUpstreamURL(path)}, nil
		}
		// M3 同步音频（契约 §8.2）：minimax 账户的 speech 请求由 gatewaymedia
		// 注册表的 minimax t2a_v2 adapter 承载（URL/body 改写 + 响应 hex 解码
		// 转换），/v1/t2a_v2 是 /v1 前缀形态，走 openai 归一；openai 族其它
		// provider 的 speech 维持直连透传。
		if adapter, ir, ok, speechErr := d.minimaxSpeechRequest(req, account); speechErr != nil {
			return nil, speechErr
		} else if ok {
			path, _, err := adapter.BuildRequest(ir)
			if err != nil {
				return nil, geminiSpeechAdapterBoundaryError(err)
			}
			openaiURL, urlErr := gatewayopenai.BuildUpstreamURL(account.BaseURL, path)
			if urlErr != nil {
				return nil, urlErr
			}
			return []string{openaiURL}, nil
		}
		// openai-compatible (openai / hybrid and any other OpenAI-style
		// upstream): v2 直拼——base_url 即版本根 + 入站剥 /v1 后的 opPath
		//（不再补 /v1）。2026-11-07 跨协议 Responses→Chat 桥退役：原
		// BUG-0178 的 responses→chat 路径改写与 accountHasNativeResponsesModes
		// 守卫随桥删除；协议等价映射（同族改名）不改变请求路径，模型改名由
		// driver body transform 承载。
		// 向量协议（《对外协议面对齐 new-api 设计》§4.5）：qwen 走兼容模式
		// /compatible-mode/v1/embeddings，其余厂商走 openai 直拼 /embeddings。
		// /v1/embeddings/multimodal 不命中本分支（维持方舟私有透传）。
		if req.MethodUpper() == http.MethodPost && chainIsEmbeddingsRequestPath(req.PathAndQuery()) {
			upstreamURL, urlErr := chainEmbeddingsUpstreamURL(account, req)
			if urlErr != nil {
				return nil, urlErr
			}
			return []string{upstreamURL}, nil
		}
		// 重排协议（《对外协议面对齐 new-api 设计》§4.4）：qwen 走 DashScope
		// text-rerank 服务路径，其余厂商走 openai 直拼 /rerank；在建 URL 前
		// 与通用映射/媒体分支隔离，避免请求路径被当成 chat 处理。
		if req.MethodUpper() == http.MethodPost && gatewayrerank.IsRequestPath(req.PathAndQuery()) {
			upstreamURL, urlErr := chainRerankUpstreamURL(account, req)
			if urlErr != nil {
				return nil, urlErr
			}
			return []string{upstreamURL}, nil
		}
		pathAndQuery := req.PathAndQuery()
		// 对话批（通义百炼对话承接）：qwen chat 通用 opPath 恒定拼厂商前缀
		// /compatible-mode/v1（R6，chainQwenChatPathPrefix，registry preset
		// qwen_dashscope 同源）后与 base_url 直拼——官方 origin 形态 base +
		// /compatible-mode/v1/chat/completions。volcengine 不再有专用分支：
		// ark 的 /api/v3 版本服务根由账户 base_url 版本根承载（v2 契约），
		// chat/images/embeddings 与其他 openai 族同走 openai 直拼归一。
		// 仅 chat 路径进 qwen 归一：模型映射与
		// responses→chat 桥改写后的路径同为 /chat/completions，一并覆盖；
		// 其余路径（媒体面有专用 adapter 分支承接）维持 openai 归一不变。
		if chainIsChatCompletionsPathAndQuery(pathAndQuery) {
			if chainNormalizeProviderToken(account.VendorCode) == "qwen" {
				upstreamURL, urlErr := chainQwenChatUpstreamURL(account.BaseURL, pathAndQuery)
				if urlErr != nil {
					return nil, urlErr
				}
				return []string{upstreamURL}, nil
			}
		}
		openaiURL, urlErr := gatewayopenai.BuildUpstreamURL(account.BaseURL, pathAndQuery)
		if urlErr != nil {
			return nil, urlErr
		}
		return []string{openaiURL}, nil
	}
}

// buildGatewayUpstreamRequestParts mirrors buildGatewayUpstreamRequestParts:
// upstream headers + body for one account. Codex OAuth accounts run through
// the dedicated request-parts builder; standard accounts forward the client
// body (model mapping applied through the openai driver transform when the
// account resolves a mapping) with the protocol auth header injected.
// 导出方法 BuildGatewayUpstreamRequestParts（chain_switchtarget.go）在构造
// 成功后冻结本请求的 SwitchTarget。
// M1 同步音频：gemini 账户的 speech 请求经 gatewaymedia adapter 改写
// （音频设计 §5），在协议透传之前短路返回。
func (d *chainProviderDriver) buildGatewayUpstreamRequestParts(
	ctx context.Context,
	req *gatewaypreauth.GatewayRequest,
	account gatewaydispatch.AccountCandidate,
	identity gatewaydispatch.UsageIdentity,
	requestClientCompatibility string,
) (gatewaydispatch.PreparedRequestParts, error) {
	_ = ctx
	_ = identity
	if req == nil {
		return gatewaydispatch.PreparedRequestParts{}, fmt.Errorf("构建上游请求缺少请求上下文")
	}
	// 重排协议（设计 §4.4）：请求体在通用映射/compatibility 链之前解析校验并
	// 按厂商构造（qwen DashScope / 其余 Cohere 透传），与媒体 adapter 同属
	// 「构造期短路」形态；校验错误是本地 400，不进入上游重试。
	if parts, ok, rerankErr := d.chainRerankRequestParts(req, account); rerankErr != nil {
		return gatewaydispatch.PreparedRequestParts{}, rerankErr
	} else if ok {
		return parts, nil
	}
	// 向量协议（设计 §4.5）：OpenAI 形态透传，不进入 chat 模型映射/兼容性
	// 改写链（否则 /v1/embeddings 会被当成 chat 请求处理）。
	if parts, ok, embeddingsErr := d.chainEmbeddingsRequestParts(req, account); embeddingsErr != nil {
		return gatewaydispatch.PreparedRequestParts{}, embeddingsErr
	} else if ok {
		return parts, nil
	}
	// M2 视频创建（媒体设计 §5）：adapter 出站报文（URL 与 body 同源
	// adapter.Create），在协议透传之前短路返回；客户端 body 不进通用映射/
	// compatibility 链（统一参数规范 L1/L2/L3 已在归一层完成）。M3 qwen 起
	// adapter 可声明厂商私有创建头（ExtraHeaders，DashScope 异步任务约定
	// X-DashScope-Async，契约 §10.1）——在此注入；既有 provider 的 ExtraHeaders
	// 为 nil 零差异。
	if videoPlan, videoErr := d.videoCreateRequest(req, account); videoPlan != nil {
		headers := upstreamHeadersOf(req, account)
		headers.Set("Content-Type", "application/json")
		for name, value := range videoPlan.createRequest.ExtraHeaders {
			headers.Set(name, value)
		}
		return gatewaydispatch.PreparedRequestParts{Headers: headers, Body: videoPlan.createRequest.Body}, nil
	} else if videoErr != nil {
		return gatewaydispatch.PreparedRequestParts{}, videoErr
	}
	// M3f 长音频任务创建（POST /v1/audio/jobs，媒体设计 §4.2/§5）：结构与
	// 视频创建短路一致——adapter 出站报文（URL 与 body 同源 adapter.Create）
	// 在协议透传之前短路返回；qwen paraformer 的 ExtraHeaders 携带
	// X-DashScope-Async: enable（2026-11-20 实测缺头 403），火山臂无私有头。
	if audioPlan, audioErr := d.audioJobCreateRequest(req, account); audioPlan != nil {
		headers := upstreamHeadersOf(req, account)
		headers.Set("Content-Type", "application/json")
		for name, value := range audioPlan.createRequest.ExtraHeaders {
			headers.Set(name, value)
		}
		// 火山长转写臂（契约 §9.2）：openspeech 语音服务域独立鉴权面——
		// X-Api-Key: <speech_token> 单头，删掉通用透传预设的 Authorization
		//（ark Bearer），不得让两个鉴权头并存出站（同 TTS 分支语义）。
		if chainAudioJobAdapterKeyOfProvider(account.VendorCode) == "volcengine" {
			token, credErr := chainVolcengineSpeechCredentials(account)
			if credErr != nil {
				return gatewaydispatch.PreparedRequestParts{}, credErr
			}
			headers.Del("Authorization")
			headers.Set("X-Api-Key", token)
		}
		return gatewaydispatch.PreparedRequestParts{Headers: headers, Body: audioPlan.createRequest.Body}, nil
	} else if audioErr != nil {
		return gatewaydispatch.PreparedRequestParts{}, audioErr
	}
	// 火山 openspeech 同步转写（对外 /v1/audio/transcriptions）：multipart
	// 文件经 adapter 转 base64 极速版请求报文；鉴权与长转写同面（X-Api-Key
	// speech_token，删掉通用 Authorization）。翻译面当前无上游对应能力，
	// 显式 400，不把转写结果冒充翻译。
	if transcriptionRequest, ok, transcriptionErr := d.volcengineTranscriptionRequest(req, account); transcriptionErr != nil {
		return gatewaydispatch.PreparedRequestParts{}, transcriptionErr
	} else if ok {
		adapter := gatewaymedia.TranscriptionAdapterForProvider("volcengine")
		if adapter == nil {
			return gatewaydispatch.PreparedRequestParts{}, gatewaypreauth.NewGatewayRequestValidationError("火山同步转写 adapter 未注册")
		}
		_, body, extraHeaders, buildErr := adapter.BuildRequest(*transcriptionRequest)
		if buildErr != nil {
			return gatewaydispatch.PreparedRequestParts{}, geminiSpeechAdapterBoundaryError(buildErr)
		}
		token, credErr := chainVolcengineSpeechCredentials(account)
		if credErr != nil {
			return gatewaydispatch.PreparedRequestParts{}, credErr
		}
		headers := upstreamHeadersOf(req, account)
		headers.Set("Content-Type", "application/json")
		headers.Del("Authorization")
		headers.Set("X-Api-Key", token)
		for name, value := range extraHeaders {
			headers.Set(name, value)
		}
		return gatewaydispatch.PreparedRequestParts{Headers: headers, Body: body}, nil
	}
	// M1 同步音频：gemini speech adapter 分派（URL/body 同源 BuildRequest）。
	if adapter, ir, ok, speechErr := d.geminiSpeechRequest(req, account); speechErr != nil {
		return gatewaydispatch.PreparedRequestParts{}, speechErr
	} else if ok {
		_, body, err := adapter.BuildRequest(ir)
		if err != nil {
			return gatewaydispatch.PreparedRequestParts{}, geminiSpeechAdapterBoundaryError(err)
		}
		headers := upstreamHeadersOf(req, account)
		headers.Set("Content-Type", "application/json")
		return gatewaydispatch.PreparedRequestParts{Headers: headers, Body: body}, nil
	}
	// M3 同步音频：minimax t2a_v2 adapter 分派（URL/body 同源 BuildRequest，
	// 契约 §8.2；metadata 已投影进 SpeechRequest）。
	if adapter, ir, ok, speechErr := d.minimaxSpeechRequest(req, account); speechErr != nil {
		return gatewaydispatch.PreparedRequestParts{}, speechErr
	} else if ok {
		_, body, err := adapter.BuildRequest(ir)
		if err != nil {
			return gatewaydispatch.PreparedRequestParts{}, geminiSpeechAdapterBoundaryError(err)
		}
		headers := upstreamHeadersOf(req, account)
		headers.Set("Content-Type", "application/json")
		return gatewaydispatch.PreparedRequestParts{Headers: headers, Body: body}, nil
	}
	// M6 同步音频（契约 §7.2）：glm 账户的 speech 请求走 openai 透传——唯一
	// body 改写是 metadata 扩展包只新增进上游 body（不覆盖既有路径，官方
	// 厂商扩展 ref_audio/ref_text 声音复刻参数），网关私有 metadata
	// 通道键不透传上游；无扩展参数时维持字节级透传（不进本分支）。
	// transcriptions/translations（multipart 表单）零改写，由通用透传链转发
	//（URL 已在 BuildGatewayUpstreamURLsForAccount 归一）。
	if body, ok, speechBodyErr := d.glmSpeechUpstreamBody(req, account); speechBodyErr != nil {
		return gatewaydispatch.PreparedRequestParts{}, geminiSpeechAdapterBoundaryError(speechBodyErr)
	} else if ok {
		headers := upstreamHeadersOf(req, account)
		headers.Set("Content-Type", "application/json")
		return gatewaydispatch.PreparedRequestParts{Headers: headers, Body: body}, nil
	}
	// M6 同步音频（契约 §9.2；2026-10-17 迁移批 /api/v3/tts/create 面）：
	// volcengine 账户的 speech 请求经火山 TTS adapter 改写报文；鉴权
	// `X-Api-Key: <speech_token>` 单头单值（新版语音控制台 API Key——与
	// ark API Key 独立，不能复用 openai 族 Bearer 形态，故在
	// upstreamHeadersOf 之后覆盖该头；旧 `Bearer;` 分号形态随旧端点废弃）。
	if adapter, ir, ok, speechErr := d.volcengineSpeechRequest(req, account); speechErr != nil {
		return gatewaydispatch.PreparedRequestParts{}, speechErr
	} else if ok {
		token, credErr := chainVolcengineSpeechCredentials(account)
		if credErr != nil {
			return gatewaydispatch.PreparedRequestParts{}, credErr
		}
		_, body, err := adapter.BuildRequest(ir)
		if err != nil {
			return gatewaydispatch.PreparedRequestParts{}, geminiSpeechAdapterBoundaryError(err)
		}
		headers := upstreamHeadersOf(req, account)
		headers.Set("Content-Type", "application/json")
		// X-Api-Key 是语音服务域的独立鉴权面：删掉通用透传预设的
		// Authorization（ark Bearer），不得让两个鉴权头并存出站。
		headers.Del("Authorization")
		headers.Set("X-Api-Key", token)
		// 流式 TTS 面（seed-tts-2.0）要求 X-Api-Resource-Id 头（模型名即
		// 资源 ID，2026-10-18 A 级实测：缺失即 45000030 "extract request
		// resource id" 失败）；同步面无此头。
		if gatewaymedia.IsVolcengineTTSStreamModel(ir.Model) {
			headers.Set("X-Api-Resource-Id", gatewaymedia.VolcengineTTSStreamModel)
		}
		return gatewaydispatch.PreparedRequestParts{Headers: headers, Body: body}, nil
	}
	if normalizeProtocol(account.ProtocolCode) == driverProtocolGemini && geminiAccountUsesCodeAssistRuntime(account) {
		return d.buildGeminiCodeAssistRequestParts(req, account)
	}
	if isCodexOAuthAccount(account) {
		modelOverride := canonicalAccountModel(req, account)
		// D-151（BUG-0175）：请求期能力解析 + body 应用。Node
		// gpt/driver.ts buildUpstreamRequestParts 的 oauth 分支在构造请求前
		// 先 normalizeGptRequestOverrideCapabilitiesForGateway。目录端口与
		// 候选展开器随 driver 显式传入（T15）。
		requestOverrideCapabilities, err := gatewaydispatch.ResolveGptRequestOverrideModelCapabilities(ctx, account, modelOverride, d.gptRequestOverrideRuntime)
		if err != nil {
			return gatewaydispatch.PreparedRequestParts{}, err
		}
		// 调度内核通用化批次 3b：适配器历史清理选项改由通用 HistoryPrepPolicy
		// 承载（单一来源为 gatewaydispatch.HistoryPrepPolicyForRequest 纯函数，
		// 此处按链面已有信息重算）。isCodexOAuthAccount 分支的账户均为 oauth
		// + eligible vendor（gpt）形态，策略 Adapter 恒为 sanitize，
		// 选项取值与改造前常量 true 逐点一致（OAuth adapter 的已处理标记写入
		// 不变）；非 gpt 供应商 oauth 账户在分支外走 preserve 口径。
		historyPrepPolicy := gatewaydispatch.HistoryPrepPolicyForRequest(account, requestClientCompatibility, gatewaydispatch.GatewayRequestEndpointFamily(req))
		parts, err := gatewaydispatch.BuildOpenAIOAuthCodexRequestParts(req, req.HTTP.Header, codexAccountOf(account), codexIdentityOf(account), gatewaydispatch.OpenAIOAuthCodexRequestOptions{
			ModelOverride:                    modelOverride,
			SanitizeCodexHistory:             historyPrepPolicy.Adapter == gatewaydispatch.HistoryPrepStageSanitize,
			RequestOverrideModelCapabilities: requestOverrideCapabilities,
			// T15：覆盖应用显式传参（取代进程级全局 hook 挂载）。
			ApplyGptAccountRequestOverrides: gatewaydispatch.ApplyGptAccountRequestOverridesBody,
		})
		if err != nil {
			return gatewaydispatch.PreparedRequestParts{}, err
		}
		return gatewaydispatch.PreparedRequestParts{Headers: parts.Headers, Body: parts.Body}, nil
	}
	// D-99（BUG-0175）：openai-v1 api-key-client-compatibility 组合入口。Node
	// gpt / openai-compatible driver 的 api_key 分支在映射 body 之前先构造
	// compatibilityBody（codex_responses 客户端 + POST /responses 时把上游
	// body 规范化为 Codex Responses 形态并强制 SSE）。
	compatibilityBody, compatErr := d.buildOpenAIClientCompatibilityBody(req, requestClientCompatibility)
	if compatErr != nil {
		return gatewaydispatch.PreparedRequestParts{}, compatErr
	}
	body := clientUpstreamBody(req)
	headers := upstreamHeadersOf(req, account)
	modelMapping := d.resolveAccountModelMapping(account, req, requestClientCompatibility)
	if compatibilityBody != nil {
		body = compatibilityBody
		modelOverride := ""
		if modelMapping != nil {
			modelOverride = strings.TrimSpace(modelMapping.UpstreamModel)
		} else if canonical := canonicalAccountModel(req, account); canonical != "" {
			modelOverride = canonical
		} else if requested, ok := gatewaypreauth.RequestModel(req); ok {
			modelOverride = requested
		}
		applyOpenAIClientCompatibilityHeaders(headers, req, modelOverride, true)
	} else if modelMapping != nil {
		parsedBody := d.materializedParsedJSONObjectBody(req)
		transformed, err := d.openai.BuildUpstreamRequest(gatewayproto.BuildUpstreamRequestInput{
			Method:             req.MethodUpper(),
			ClientPathAndQuery: req.PathAndQuery(),
			// UpstreamBaseURL 供共享 driver 出站 URL 构造（JoinUpstreamURL 空
			// base 显式报错）；本调用只消费 body 转换与 stream 标志，URL 结果
			// 不出站（出站 URL 由派发 URL 构建面另行生成）。
			UpstreamBaseURL:     account.BaseURL,
			Body:                body,
			Header:              req.HTTP.Header,
			ParsedBody:          parsedBody,
			ParsedBodyAvailable: parsedBody != nil,
			ModelMapping: &gatewayproto.ResolvedModelMapping{
				SourceModel:            modelMapping.SourceModel,
				SourceMatchMode:        modelMapping.SourceMatchMode,
				SourceEndpointFamily:   modelMapping.SourceEndpointFamily,
				UpstreamModel:          modelMapping.UpstreamModel,
				MatchMode:              modelMapping.MatchMode,
				TargetMatchMode:        modelMapping.TargetMatchMode,
				UpstreamEndpointFamily: modelMapping.UpstreamEndpointFamily,
				RuntimeSource:          modelMapping.RuntimeSource,
				RuntimeRouteRuleID:     modelMapping.RuntimeRouteRuleID,
			},
		})
		if err != nil {
			return gatewaydispatch.PreparedRequestParts{}, err
		}
		body = transformed.Body
		if transformed.Stream {
			headers = headers.Clone()
			headers.Set("Accept", "text/event-stream")
		}
	}
	// D-151：api_key 账户的运行时 body 应用（Node applyGptAccountRequestOverrides
	// 的非 oauth 分支）。端点族取映射上游族，缺省回落请求族；compact 仅出现在
	// /responses/compact 端点。T14/T17：覆盖应用与 reasoning wire 归一（原独立
	// NormalizeOpenAIReasoningFieldsForUpstream 调用）合并为单次
	// parse→mutate→serialize（保序：覆盖先行、归一随后）；Read/Assert/目录
	// 能力解析各至多一次，目录端口随 driver 显式传入（T15）。
	reasoningPath := req.PathAndQuery()
	if modelMapping != nil {
		switch modelMapping.UpstreamEndpointFamily {
		case gatewayopenai.FamilyChatCompletions:
			reasoningPath = "/v1/chat/completions"
		case gatewayopenai.FamilyResponses:
			reasoningPath = "/v1/responses"
		case gatewayopenai.FamilyAnthropicMessages, gatewayopenai.FamilyGeminiGenerateContent, gatewayopenai.FamilyGeminiStreamGenerate:
			// Non-OpenAI endpoint families are intentionally left untouched.
			reasoningPath = ""
		}
	}
	// T17：请求级解析缓存仅在出站 body 仍为客户端原始 body（未经兼容体/模型
	// 映射改写）时与出站字节同源，可安全复用；改写形态传 nil 由合并层按需
	// 解析一次（缓存 map 永不被改写，后续候选尝试仍可复用）。
	var overridesParsedBody map[string]any
	if compatibilityBody == nil && modelMapping == nil {
		overridesParsedBody = d.materializedParsedJSONObjectBody(req)
	}
	// 覆盖能力解析的模型判定目标与上方 endpoint family 同一口径（映射命中取
	// 映射右侧）：命中映射时以 UpstreamModel 确定真实上游模型（AI账户上游接
	// 口能力设计 §3），目录能力必须按最终模型行解析——映射命中后出站 body 的
	// model 已被改写为 UpstreamModel，按请求模型判定会在源/目标目录行能力不
	// 一致时给最终模型写出超档值或过度降级。未命中映射时维持 RequestModel /
	// canonicalAccountModel 现状（canonical 拼写归一只对无映射场景有意义，
	// UpstreamModel 本身即精确目标；无映射账户行为逐字节不变）。
	upstreamModel := ""
	if modelMapping != nil {
		upstreamModel = modelMapping.UpstreamModel
	} else {
		if requested, ok := gatewaypreauth.RequestModel(req); ok {
			upstreamModel = requested
		}
		if canonical := canonicalAccountModel(req, account); canonical != "" {
			upstreamModel = canonical
		}
	}
	overridesBody, err := gatewaydispatch.ApplyGptAccountRequestOverridesAndNormalizeReasoningToUpstreamBody(
		ctx,
		body,
		overridesParsedBody,
		account,
		gptRequestOverrideEndpointFamily(req, account, modelMapping),
		gatewaydispatch.IsOpenAIOAuthCodexCompactRequest(req),
		upstreamModel,
		reasoningPath,
		d.gptRequestOverrideRuntime)
	if err != nil {
		return gatewaydispatch.PreparedRequestParts{}, err
	}
	body = overridesBody
	// 流式零计费修复：openai 协议标准账户的 chat completions 流式出站补
	// stream_options.include_usage（见 chainMaybeInjectChatStreamUsageOption）。
	// 注入发生在全部既有 body 组装/改写（兼容体、模型映射、gpt 覆盖、reasoning
	// 归一）之后、发出之前，不回写请求级 body 缓存（候选轮换语义不变）。
	body = chainMaybeInjectChatStreamUsageOption(req, account, modelMapping, body)
	// xAI（Grok）OAuth 透传出站的 Grok CLI 身份三头（xAI 账号接入文档口径，
	// 见 applyXaiGrokOAuthIdentityHeaders）：仅按账户与目标主机条件注入，
	// body 不再改写。
	applyXaiGrokOAuthIdentityHeaders(headers, account)
	// 媒体创建面的扩展通道是网关私有：适配器分支已在构造时报文消费
	// metadata，走到通用透传分支的（如 openai 账户的 speech 直连）必须
	// 剥除该键，避免把网关私有字段发往上游（设计 §5.1）。
	body, err = chainStripMediaExtensionKeys(req, body)
	if err != nil {
		return gatewaydispatch.PreparedRequestParts{}, err
	}
	return gatewaydispatch.PreparedRequestParts{Headers: headers, Body: body}, nil
}

// chainStripMediaExtensionKeys 在媒体创建/语音直连的通用透传 body 中剥除
// 网关私有扩展键：metadata（唯一扩展通道，适配器分支已在各自入口消费并
// 校验）与已退役的 provider_options（旧客户端携带时按未知字段忽略，不发往
// 上游）。语音直连面在此补做通道形态与规范字段冲突校验；非媒体路径零行为
// 差异。
func chainStripMediaExtensionKeys(req *gatewaypreauth.GatewayRequest, body []byte) ([]byte, error) {
	if req == nil || len(body) == 0 {
		return body, nil
	}
	speech := gatewaymedia.IsSpeechPath(req.PathAndQuery())
	if !chainIsMediaJobCreateRequest(req) && !speech {
		return body, nil
	}
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		return body, nil
	}
	raw, hasMetadata := object[gatewaymedia.MetadataKey]
	if speech && hasMetadata {
		if _, err := gatewaymedia.ExtractMetadata(raw, gatewaymedia.SpeechMetadataReserved); err != nil {
			return nil, chainMediaParamValidationError(err)
		}
	}
	if !hasMetadata {
		if _, hasProviderOptions := object[gatewaymedia.RetiredProviderOptionsKey]; !hasProviderOptions {
			return body, nil
		}
	}
	delete(object, gatewaymedia.MetadataKey)
	delete(object, gatewaymedia.RetiredProviderOptionsKey)
	encoded, err := json.Marshal(object)
	if err != nil {
		return body, nil
	}
	return encoded, nil
}

// xaiGrokCLIOAuthUpstreamHost 是 xAI Grok CLI OAuth 上游主机（xAI 账号接入
// 文档：仅当目标主机精确为该主机时补充 CLI 身份头；api.x.ai 与自定义主机
// 不得携带）。与 upstreamidentity.ApplySystemClientHeaders 的 xai oauth 分支
// 同源（identity.go EqualFold 精确主机匹配）。
const xaiGrokCLIOAuthUpstreamHost = "cli-chat-proxy.grok.com"

// applyXaiGrokOAuthIdentityHeaders 对 xAI（Grok）OAuth 账户的通用透传出站
// 补充 Grok CLI 身份三头（docs/functions/xAI账号接入.md「路由与身份」）：
// X-XAI-Token-Auth: xai-grok-cli、x-grok-client-version 与
// xai-grok-workspace/<version> User-Agent，版本取
// upstreamidentity.EffectiveGrokCLIVersion()（内置锚点 + 手动/自动跟版覆盖
// 同源）。触发条件：账户为 oauth 且 vendor 为 xai，目标主机（账户连接行
// BaseURL）精确等于 xaiGrokCLIOAuthUpstreamHost；其余条件（api.x.ai、自定义
// 主机、非 xai oauth 账户）一律不注入。
//
// 采用 Set（覆盖）而非「客户端未带 UA 才注入」：主链透传保留客户端原 UA，
// 而上游对 cli-chat-proxy.grok.com 强制 Grok CLI 版本门槛（低于门槛返回
// 426 Upgrade Required），客户端 UA 不满足门槛；覆盖语义对齐主链 anthropic
// OAuth CLI 身份先例（applyAnthropicOAuthCliIdentityHeaders）。头名与
// upstreamidentity 包 xai 分支一致；不复制版本字面量（版本守卫测试锁定）。
func applyXaiGrokOAuthIdentityHeaders(headers http.Header, account gatewaydispatch.AccountCandidate) {
	if headers == nil || account.Type != "oauth" || account.VendorCode != "xai" {
		return
	}
	parsed, err := url.Parse(strings.TrimSpace(account.BaseURL))
	if err != nil || !strings.EqualFold(parsed.Hostname(), xaiGrokCLIOAuthUpstreamHost) {
		return
	}
	grokVersion := upstreamidentity.EffectiveGrokCLIVersion()
	headers.Set("User-Agent", "xai-grok-workspace/"+grokVersion)
	headers.Set("X-XAI-Token-Auth", "xai-grok-cli")
	headers.Set("X-Grok-Client-Version", grokVersion)
}

// chainMaybeInjectChatStreamUsageOption 判定本次出站是否满足注入条件并注入
// stream_options.include_usage=true（流式零计费修复）。触发条件（全部满足）：
// openai 协议标准账户（codex OAuth / gemini code assist / 媒体 adapter 分支
// 均已在本函数更早分支短路返回）；最终出站路径为 chat completions——客户端
// chat 路径，或模型映射 / responses→chat 桥改写后的最终出站路径（改写规则与
// BuildGatewayUpstreamURLsForAccount 的 pathAndQuery 改写逐点一致：映射改写仅
// 在账户无原生 Responses 端点模式时生效，chat→responses 等其它族出站不注入）；
// 请求 body stream == true（stream 读取复用 ingress BodyState 已解析结果，
// 不重复解析）；body 缺少 stream_options 或 stream_options.include_usage !=
// true。非流式与非 chat 出站零改动。注入对 body 的改写是字节级最小 splice
// （快路径）或罕见形态下的整体重序列化（stream_options 已存在但未带
// include_usage=true；与模型映射改写同源的序列化适配），见
// chainInjectChatStreamUsageOption。
func chainMaybeInjectChatStreamUsageOption(
	req *gatewaypreauth.GatewayRequest,
	account gatewaydispatch.AccountCandidate,
	modelMapping *gatewayproto.ResolvedModelMapping,
	body []byte,
) []byte {
	if req == nil || len(body) == 0 {
		return body
	}
	if normalizeProtocol(account.ProtocolCode) != driverProtocolOpenAI {
		return body
	}
	if !gatewaypreauth.RequestStream(req) {
		return body
	}
	// 2026-11-07 桥退役：responses→chat 路径改写随桥删除；注入判定直接按
	// 客户端出站路径（协议等价映射不改变路径）。
	outboundPathAndQuery := req.PathAndQuery()
	if !chainIsChatCompletionsPathAndQuery(outboundPathAndQuery) {
		return body
	}
	return chainInjectChatStreamUsageOption(body)
}

// chainStreamOptionsPropertyName 是顶层 stream_options 属性名的字节形态
// （快路径预筛：body 完全不含该片段时可直接字节级 splice，零解析）。
var chainStreamOptionsPropertyName = []byte(`"stream_options"`)

// chainInjectChatStreamUsageOption 把 "stream_options":{"include_usage":true}
// 注入 chat completions 出站 body。选择依据：出站点可能只有原始 body 字节
// （零解析大 body 契约），因此主路径不做任何 JSON 解析——body 不含
// "stream_options" 片段时，在顶层对象首键前做字节级 splice（除插入片段外
// 客户端字节逐字节保留，浮点精度/键序/未知字段零扰动）；body 含该片段时
// （罕见形态）才解析做语义判定：include_usage 已为 true 保持原样（客户端
// 显式要求），否则克隆顶层与 stream_options 子对象整体重序列化（不改
// 请求级解析缓存；json.Unmarshal 产物 + 纯 JSON 值注入，Marshal 恒成功）。
// 判定失败（非 JSON 对象）维持原样不注入，不改变既有失败语义。
func chainInjectChatStreamUsageOption(body []byte) []byte {
	objectStart := bytes.IndexByte(body, '{')
	if objectStart < 0 {
		return body
	}
	if !bytes.Contains(body, chainStreamOptionsPropertyName) {
		return chainSpliceStreamUsageOptionAt(body, objectStart)
	}
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil || root == nil {
		return body
	}
	raw, exists := root["stream_options"]
	if !exists {
		// 片段命中来自嵌套键或字符串值：顶层无 stream_options，同快路径 splice。
		return chainSpliceStreamUsageOptionAt(body, objectStart)
	}
	options, ok := raw.(map[string]any)
	if !ok {
		// stream_options 存在但不是对象（null 等）：整体重序列化替换为注入形态。
		next := chainCloneJSONObject(root)
		next["stream_options"] = map[string]any{"include_usage": true}
		return chainMarshalUpstreamJSONBody(next)
	}
	if requested, _ := options["include_usage"].(bool); requested {
		return body
	}
	next := chainCloneJSONObject(root)
	optionsCopy := make(map[string]any, len(options)+1)
	for key, value := range options {
		optionsCopy[key] = value
	}
	optionsCopy["include_usage"] = true
	next["stream_options"] = optionsCopy
	return chainMarshalUpstreamJSONBody(next)
}

// chainSpliceStreamUsageOptionAt 在 body 的顶层对象起始 `{`（objectStart）后
// 插入 stream_options 注入片段：非空对象插入 `"stream_options":{...},`，
// 空对象（`{}`）直接替换为注入形态，避免产生尾逗号非法 JSON。
func chainSpliceStreamUsageOptionAt(body []byte, objectStart int) []byte {
	const injected = `"stream_options":{"include_usage":true}`
	rest := body[objectStart+1:]
	index := 0
	for index < len(rest) && (rest[index] == ' ' || rest[index] == '\t' || rest[index] == '\n' || rest[index] == '\r') {
		index++
	}
	out := make([]byte, 0, len(body)+len(injected)+1)
	out = append(out, body[:objectStart+1]...)
	if index < len(rest) && rest[index] == '}' {
		out = append(out, injected...)
	} else {
		out = append(out, injected...)
		out = append(out, ',')
	}
	out = append(out, body[objectStart+1:]...)
	return out
}

// chainCloneJSONObject 浅拷贝顶层对象（值与请求级解析缓存共享，注入路径不
// 改写任何既有键值）。
func chainCloneJSONObject(root map[string]any) map[string]any {
	next := make(map[string]any, len(root)+1)
	for key, value := range root {
		next[key] = value
	}
	return next
}

// chainMarshalUpstreamJSONBody 复用 gatewaybody 序列化设施（SetEscapeHTML(false)
// 对齐 JSON.stringify 的既有适配）；根对象来自 json.Unmarshal 产物加纯 JSON
// 值注入，Encode 恒成功。
func chainMarshalUpstreamJSONBody(body map[string]any) []byte {
	return gatewaybody.SerializeGatewayJSONObject(body).Raw
}

// buildGeminiCodeAssistRequestParts 对齐 Node buildGeminiCodeAssistRequestParts
// （code-assist-runtime.ts:51-70；探针 probe.go:1005-1020 为流式参照）：上游
// 恒定 /v1internal:streamGenerateContent?alt=sse 流式端点，请求体包装为
// {model, project, request}，头部为全新集合（authorization + content-type +
// GeminiCLI user-agent），不透传客户端其他头。model 优先取模型映射的上游
// 拼写，否则用请求模型。
func (d *chainProviderDriver) buildGeminiCodeAssistRequestParts(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) (gatewaydispatch.PreparedRequestParts, error) {
	if !isGeminiCodeAssistGenerationRequest(req) {
		return gatewaydispatch.PreparedRequestParts{}, fmt.Errorf("Gemini Code Assist / Google One OAuth 仅支持 generateContent 与 streamGenerateContent")
	}
	model := ""
	if mapping := d.resolveAccountModelMapping(account, req, ""); mapping != nil {
		model = strings.TrimSpace(mapping.UpstreamModel)
	}
	if model == "" {
		if requested, ok := gatewaypreauth.RequestModel(req); ok {
			model = strings.TrimSpace(requested)
		}
	}
	if model == "" {
		return gatewaydispatch.PreparedRequestParts{}, fmt.Errorf("Gemini Code Assist 请求缺少 model")
	}
	project := accountCredentialText(account, "project_id")
	if project == "" {
		return gatewaydispatch.PreparedRequestParts{}, fmt.Errorf("Gemini Code Assist / Google One OAuth 缺少 project_id")
	}
	raw := clientUpstreamBody(req)
	if len(raw) == 0 {
		return gatewaydispatch.PreparedRequestParts{}, fmt.Errorf("Gemini Code Assist 请求体不能为空")
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return gatewaydispatch.PreparedRequestParts{}, fmt.Errorf("Gemini Code Assist 请求体必须是有效的 JSON 对象")
	}
	requestObject, ok := decoded.(map[string]any)
	if !ok {
		return gatewaydispatch.PreparedRequestParts{}, fmt.Errorf("Gemini Code Assist 请求体必须是 JSON 对象")
	}
	// 值全部来自 JSON 反序列化结果与字符串标量，Marshal 恒成功（w2 登记）。
	body, _ := json.Marshal(map[string]any{"model": model, "project": project, "request": requestObject})
	credential := account.APIKey
	if credential == "" && len(account.APIKeys) > 0 {
		credential = account.APIKeys[0]
	}
	headers := http.Header{}
	if credential != "" {
		headers.Set("Authorization", "Bearer "+credential)
	}
	headers.Set("Content-Type", "application/json")
	headers.Set("User-Agent", upstreamidentity.EffectiveGeminiCLIUserAgent())
	return gatewaydispatch.PreparedRequestParts{Headers: headers, Body: body}, nil
}

// canonicalAccountModel returns the configured account spelling for a
// direct model match. An empty result means the account has
// no explicit supported-model constraint or the request model was unavailable.
func canonicalAccountModel(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) string {
	if req == nil {
		return ""
	}
	requestedModel, ok := gatewaypreauth.RequestModel(req)
	if !ok {
		return ""
	}
	for _, candidate := range account.SupportedModels {
		if strings.TrimSpace(candidate) == strings.TrimSpace(requestedModel) {
			return strings.TrimSpace(candidate)
		}
	}
	return ""
}

// AccountSupportsGatewayRequest mirrors accountSupportsGatewayRequest: the
// protocol surface matches the account and the requested model is reachable
// through supported models or a resolved mapping.
func (d *chainProviderDriver) AccountSupportsGatewayRequest(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate, requestClientCompatibility string) bool {
	return d.gatewayRequestCapabilityMismatchReasonFor(req, account, requestClientCompatibility) == ""
}

// GatewayRequestCapabilityMismatchReason mirrors
// gatewayRequestCapabilityMismatchReason: the shared mismatch reason for the
// candidate set, empty when every account is compatible.
func (d *chainProviderDriver) GatewayRequestCapabilityMismatchReason(req *gatewaypreauth.GatewayRequest, accounts []gatewaydispatch.AccountCandidate) string {
	for _, account := range accounts {
		if reason := d.gatewayRequestCapabilityMismatchReasonFor(req, account, ""); reason != "" {
			return reason
		}
	}
	return ""
}

func (d *chainProviderDriver) gatewayRequestCapabilityMismatchReasonFor(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate, requestClientCompatibility string) string {
	protocol := normalizeProtocol(account.ProtocolCode)
	switch protocol {
	case driverProtocolAnthropic:
		if req != nil && !gatewayanthropic.IsNativeRequest(req.HTTP) {
			return "anthropic_native_unsupported"
		}
	case driverProtocolGemini:
		if req != nil {
			// M1 同步音频：speech 形态经 gemini TTS adapter 承载（音频设计
			// §5），不要求 gemini 原生路径族，也不受 code assist 运行时门
			// （geminiSpeechRequest 对 code assist 账户自身短路拒绝）；后续
			// endpoint mode 与模型门继续生效（audio_speech mode 过滤沿
			// images_json 语义）。M3 视频：POST /v1/video/generations 创建形态同理由
			// veo adapter 承载（契约 §5.2），不要求原生路径族，但 code
			// assist 运行时仍不支持（predictLongRunning 不在其端点集）；
			// video_create 端点模式门继续生效。
			if !gatewaymedia.IsSpeechPath(req.PathAndQuery()) {
				if !chainIsVideoCreateRequest(req) && !gatewaygemini.IsNativeRequest(req.HTTP) {
					return "gemini_native_unsupported"
				}
				// Code Assist / Google One OAuth 仅支持 generateContent 与
				// streamGenerateContent（Node accountSupportsRequest 同门）。
				if geminiAccountUsesCodeAssistRuntime(account) && !isGeminiCodeAssistGenerationRequest(req) {
					return "gemini_code_assist_unsupported_endpoint"
				}
			}
		}
	}
	// Client compatibility 裁决（E2E-FINDING #7）：Node 的
	// accountSupportsGatewayRequest 链（registry.ts:88-102）不做「账户列 vs
	// 请求类」对称比较——gpt 驱动只有 OAuth 只服务 codex_responses 的门
	//（gpt/driver.ts accountSupportsRequest:279-283），anthropic / gemini
	// 驱动不消费 requestClientCompatibility；兼容列的调度作用由写侧端点
	// 模式默认集（credentials supported_endpoint_modes）与 D-155 端点模式
	// 门承接。此前 Go 侧的对称 EqualFold pinned 比较与 derive 落列组合会把
	// 普通 chat 客户端（openai_standard 请求类）从 gpt+api_key 账户
	//（codex_responses 列）上挤掉，或把 codex 客户端恒淘汰（列 openai_standard
	// 的存量数据）——两个方向都与 Node 语义冲突，故不在此比较。
	// D-99 eliminated 裁决（Node gpt/driver.ts accountSupportsRequest）：
	// GPT/Codex 管理式 OAuth 只服务 codex_responses 客户端形态，其他客户端
	// 兼容类直接淘汰。供应商边界：本门按
	// gatewaydispatch.CodexOAuthVendorEligible 收窄到 gpt 的 oauth 账户
	// （与 isCodexOAuthAccount 同判据）；xAI（Grok）OAuth 等已知
	// 非 gpt 供应商的 oauth 账户不再被本门淘汰——普通 openai_standard 客户端
	// 的 /v1/responses 由其承接（docs/functions/xAI账号接入.md 协议边界），
	// /chat/completions 仍由账户 responses-only endpoint modes 阻断
	//（endpointModeMismatchReason → endpoint_mode_unsupported），本门不承担
	// 端点面职责。
	if account.Type == "oauth" && gatewaydispatch.CodexOAuthVendorEligible(account.VendorCode) &&
		requestClientCompatibility != "" &&
		!strings.EqualFold(requestClientCompatibility, "codex_responses") {
		return "oauth_account_client_compatibility_unsupported"
	}
	// D-155（BUG-0175）：SupportedEndpointModes 消费。此前派发链对账户端点
	// 模式零消费，映射许可表成为唯一放行闸门。
	// 域闸门（五域退役修订，AI 账户上游接口能力设计 §4）：mode 过滤前先按
	// 「账户能力域 = 请求域」匹配——五域账户运行时声明投影恒空后，mode 过滤
	// 对五域不再生效，域闸门是候选域隔离的唯一防线；请求域无法派生（空族等
	// 未闸门形态）时不做域过滤保持放行。reason 对齐 BUG-0325 逐账户机制。
	if reason := chainCapabilityDomainMismatchReason(req, account); reason != "" {
		return reason
	}
	if reason := d.endpointModeMismatchReason(req, account, requestClientCompatibility); reason != "" {
		return reason
	}
	// 火山语音域凭据门（2026-11-06 深挖复审 F2）：账户声明了 audio_speech /
	// audio_job_* 端点但没有 speech_token 时，它对语音请求本就不具备能力。
	// 只在派发后校验会把整组候选拖入终态 400（同组健康账户也接不到请求），
	// 因此在候选过滤阶段按能力不匹配剔除；派发层
	// chainVolcengineSpeechCredentials 的 400 仍保留为最后防线。
	if reason := chainVolcengineSpeechCredentialMismatchReason(req, account); reason != "" {
		return reason
	}
	requestedModel := ""
	if req != nil {
		if model, ok := gatewaypreauth.RequestModel(req); ok {
			requestedModel = model
		}
	}
	if requestedModel == "" {
		return ""
	}
	// §5.3/§8：空支持项（含只有 prefix 的纯通配集合）是数据异常，不匹配任意
	// 模型——不再保留 Node `supportedModels null` 的「无约束接受一切」兜底；
	// 下方 §6.4 解析对无 exact 锚点的集合恒不命中，按 model_unsupported 淘汰。
	// 模型可执行判定唯一走 §6.4 解析（自定义模型与模型映射设计 §6.4；计划 P3
	// 等价组全量退役）：exact/prefix 支持项直连与启用映射（含 prefix 替换）
	// 任一命中即放行；未命中即 model_unsupported，不再保留 volcengine TTS 占
	// 位名↔现役名等价兜底。
	if d.accountModelResolutionHit(account, req, requestedModel) {
		return ""
	}
	return "model_unsupported"
}

// requestMappingSourceFamilyOf returns the request-side source endpoint family
// in the stored model-mapping vocabulary (chat_completions / responses /
// messages / generate_content / stream_generate_content / count_tokens /
// images / embeddings / rerank / video_generation / tts). 路径词表唯一来源
// 是 gatewayrouting.EndpointFamilyFromPath（与 preflight / routing /
// dispatch 同实现）；媒体映射族不在路径词表内，作为追加臂；未知路径保持
// 历史默认 chat_completions（构造/记账/冻结与候选过滤两层口径一致）。
func requestMappingSourceFamilyOf(req *gatewaypreauth.GatewayRequest) string {
	if req == nil {
		return gatewayopenai.FamilyChatCompletions
	}
	path := gatewaypreauth.RequestPathWithoutQuery(req)
	method := req.MethodUpper()
	if family := gatewayrouting.EndpointFamilyFromPath(method, path); family != "" {
		return family
	}
	if method == http.MethodPost {
		// M4b 媒体映射（媒体设计 §9 hybrid 行）：仅创建形态归媒体映射族
		// （任务面 GET/DELETE 走账户亲和直连，不经映射解析）。
		switch chainStripGatewayVersionPrefix(strings.ToLower(strings.TrimSpace(path))) {
		case "/video/generations":
			return gatewayopenai.FamilyVideoGeneration
		case "/audio/speech":
			return gatewayopenai.FamilyTts
		}
	}
	return gatewayopenai.FamilyChatCompletions
}

// resolveAccountModelMapping resolves the account mapping for the request
// model through the shared openai resolver (Node resolveOpenAICaccountModelMapping
// source of truth shared with the routing layer). 实现是 §6.4 账户内解析
// （gatewayopenai.ResolveAccountModel，消费账户支持项 exact/prefix 全集）的
// 薄封装：只返回映射命中（nil = 无映射，直连透传），匹配逻辑唯一函数源在
// accountmodel.Resolve；prefix 映射的 UpstreamModel 已是替换后的具体出站名。
func (d *chainProviderDriver) resolveAccountModelMapping(account gatewaydispatch.AccountCandidate, req *gatewaypreauth.GatewayRequest, _ string) *gatewayproto.ResolvedModelMapping {
	requestedModel := ""
	if req != nil {
		if model, ok := gatewaypreauth.RequestModel(req); ok {
			requestedModel = model
		}
	}
	if requestedModel == "" {
		return nil
	}
	resolution := gatewayopenai.ResolveAccountModel(openAIModelResolutionAccountOf(account), requestedModel, requestMappingSourceFamilyOf(req))
	if resolution == nil || resolution.MatchKind != accountmodel.MatchKindMapping {
		return nil
	}
	return &gatewayproto.ResolvedModelMapping{
		SourceModel:            openAIModelMappingSourceOf(account, resolution.MappingIndex),
		SourceMatchMode:        resolution.SourceMatchMode,
		SourceEndpointFamily:   resolution.SourceEndpointFamily,
		UpstreamModel:          resolution.OutboundModel,
		MatchMode:              resolution.MatchMode,
		TargetMatchMode:        resolution.TargetMatchMode,
		UpstreamEndpointFamily: resolution.TargetEndpointFamily,
	}
}

// accountModelResolutionHit 报告请求模型在该账户上按 §6.4 解析可执行（直连
// 或映射命中）；driver 能力链的 model_unsupported 判定入口。
func (d *chainProviderDriver) accountModelResolutionHit(account gatewaydispatch.AccountCandidate, req *gatewaypreauth.GatewayRequest, requestedModel string) bool {
	return gatewayopenai.ResolveAccountModel(openAIModelResolutionAccountOf(account), requestedModel, requestMappingSourceFamilyOf(req)) != nil
}

// upstreamHeadersOf builds the upstream headers: authentication, hop-by-hop,
// local-profile and proxy-chain headers are dropped, then the protocol
// credential header is injected through the per-protocol auth form branches
// (BUG-0174 M-4/M-5).
//
// Accept-Encoding 与代理链头必须由网关自己决定（T235）：客户端直通
// "zstd,gzip" 时上游会回 zstd，而网关响应解码器只支持 br/gzip/deflate/
// identity，已真实发出的请求会在解码阶段失败并丢掉用量行的账号归属。
// 请求体压缩头 Content-Encoding 不在此列：网关不解压请求体，删除该头会
// 让上游按明文解析压缩字节。
//
// x-openai-* / x-stainless-* 是例外：Codex / Claude Code 客户端身份依赖
// 这些头（例如 x-openai-subagent、X-Stainless-Runtime），不能按通用 SDK
// 噪声一并删除；本地 x-juhe-client-profile 则必须过滤。
func upstreamHeadersOf(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) http.Header {
	headers := req.HTTP.Header.Clone()
	// 认证头：客户端凭据一律不外发，由下方协议分支替换。
	for _, name := range []string{
		"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Api-Key",
		"OpenAI-Api-Key", "Anthropic-Api-Key", "Cookie", "Set-Cookie",
	} {
		deleteHeaderFold(headers, name)
	}
	// hop-by-hop：由当前连接重建，不得透传。
	for _, name := range []string{
		"Host", "Content-Length", "Connection", "Keep-Alive",
		"Transfer-Encoding", "Upgrade", "Proxy-Connection",
		"Proxy-Authenticate", "Proxy-Authorization", "TE", "Trailer", "Expect",
	} {
		deleteHeaderFold(headers, name)
	}
	// 压缩协商由网关决定（T235）：删除客户端偏好后显式请求 gzip，由网关
	// 响应解码器解压。这里不使用“删除后依赖 Go transport 自动 gzip”的写法：
	// 显式头让 transport 不做透明解压，审计仍能保留上游 Content-Encoding /
	// Content-Length 事实，坏压缩体的错误分类也留在既有解码位置。
	deleteHeaderFold(headers, "Accept-Encoding")
	headers.Set("Accept-Encoding", "gzip")
	// 本地画像 / 账号上下文 / 代理链路 / tracing：不得把网关或下游身份
	// 泄露给上游。x-forwarded-* 与 x-vercel-* 按前缀整体删除。
	for _, name := range []string{
		"X-Juhe-Client-Profile",
		"Chatgpt-Account-Id", "OpenAI-Organization", "OpenAI-Project",
		"X-Real-IP", "Forwarded", "Via", "CF-Connecting-IP",
		"Traceparent", "Tracestate", "Baggage", "X-Amzn-Trace-Id",
		"X-Cloud-Trace-Context", "X-Request-Id",
	} {
		deleteHeaderFold(headers, name)
	}
	deleteHeadersWithPrefixFold(headers, "x-forwarded-")
	deleteHeadersWithPrefixFold(headers, "x-vercel-")
	credential := account.APIKey
	if credential == "" && len(account.APIKeys) > 0 {
		credential = account.APIKeys[0]
	}
	switch normalizeProtocol(account.ProtocolCode) {
	case driverProtocolAnthropic:
		applyAnthropicUpstreamAuthHeaders(headers, account, credential)
	case driverProtocolGemini:
		applyGeminiUpstreamAuthHeaders(headers, account, credential)
	default:
		if credential != "" {
			headers.Set("Authorization", "Bearer "+credential)
		}
	}
	return headers
}

// deleteHeaderFold 按大小写不敏感方式删除单值头。真实入站头由 net/http
// 规范化，但测试/直构请求可能带非规范键；http.Header.Del 只做 CanonicalKey
// 删除，非规范键会漏删。
func deleteHeaderFold(headers http.Header, name string) {
	for key := range headers {
		if strings.EqualFold(key, name) {
			delete(headers, key)
		}
	}
}

// deleteHeadersWithPrefixFold 按小写前缀删除整族头（x-forwarded-* 等）。
func deleteHeadersWithPrefixFold(headers http.Header, prefix string) {
	lowerPrefix := strings.ToLower(prefix)
	for key := range headers {
		if strings.HasPrefix(strings.ToLower(key), lowerPrefix) {
			delete(headers, key)
		}
	}
}

// anthropicOAuthBetaMergeValues 对齐 anthropicOAuthBetaHeaders
// （anthropic/driver.ts:68-73；探针 probe.go:422 逐值一致）：oauth 账户在
// 客户端 anthropic-beta 基础上合并的四个官方 CLI 标记。
var anthropicOAuthBetaMergeValues = []string{
	"claude-code-20250219",
	"oauth-2025-04-20",
	"interleaved-thinking-2025-05-14",
	"fine-grained-tool-streaming-2025-05-14",
}

// anthropicVersionHeaderValue 对齐 defaultAnthropicVersion（driver.ts:67）。
// gatewayanthropic.ProtocolVersion（"v1"）是 URL 协议段常量而非头值；
// 主链头值此前误用该常量（BUG-0174 M-4）。
const anthropicVersionHeaderValue = "2023-06-01"

// Gemini CLI 主链身份经 upstreamidentity.EffectiveGeminiCLIUserAgent()
// 运行时取（内置锚点与版本跟随说明见 upstreamidentity.GeminiCLIUserAgent；
// 历史 GEMINI_CLI_USER_AGENT 对齐背景：code-assist-runtime.ts:8）。

// glmCodingAnthropicProfileID 是 GLM Coding Anthropic 档案标识（Node
// GLM_CODING_ANTHROPIC_V1_PROFILE_ID；探针 probe.go:416 同值判定）。
const glmCodingAnthropicProfileID = "profile_glm_coding_anthropic_v1"

// applyAnthropicUpstreamAuthHeaders 对齐 Node applyAnthropicUpstreamAuthHeaders
// + anthropicVersionHeader + anthropicBetaHeader + applyAnthropicOAuthCliIdentityHeaders
// （anthropic/driver.ts:146-157/329-352/355-358/278-292；探针 probe.go:415-434
// 为已对齐参照）：oauth 账户走 Bearer access_token + beta 四标记合并 +
// CLI 身份头；GLM Coding 档案走 Bearer API Key；其余走 x-api-key；
// anthropic-version 客户端显式携带时透传，否则默认 2023-06-01。
func applyAnthropicUpstreamAuthHeaders(headers http.Header, account gatewaydispatch.AccountCandidate, credential string) {
	isOAuth := account.Type == "oauth"
	switch {
	case isOAuth:
		if token := accountCredentialText(account, "access_token"); token != "" {
			headers.Set("Authorization", "Bearer "+token)
		}
	case account.ProviderProtocolProfileID == glmCodingAnthropicProfileID:
		if credential != "" {
			headers.Set("Authorization", "Bearer "+credential)
		}
	default:
		if credential != "" {
			headers.Set("X-Api-Key", credential)
		}
	}
	version := strings.TrimSpace(headers.Get("Anthropic-Version"))
	if version == "" {
		version = anthropicVersionHeaderValue
	}
	headers.Set("Anthropic-Version", version)
	if beta := mergeAnthropicBetaHeader(headers.Get("Anthropic-Beta"), isOAuth); beta != "" {
		headers.Set("Anthropic-Beta", beta)
	}
	if isOAuth {
		applyAnthropicOAuthCliIdentityHeaders(headers)
	}
}

// mergeAnthropicBetaHeader 对齐 anthropicBetaHeader（driver.ts:361-380）：
// 客户端值在前、oauth 四标记在后，逗号切分、大小写不敏感去重、保留首次出现。
func mergeAnthropicBetaHeader(clientBeta string, isOAuth bool) string {
	values := make([]string, 0, len(anthropicOAuthBetaMergeValues)+1)
	if strings.TrimSpace(clientBeta) != "" {
		values = append(values, clientBeta)
	}
	if isOAuth {
		values = append(values, anthropicOAuthBetaMergeValues...)
	}
	seen := make(map[string]struct{}, len(values))
	merged := make([]string, 0, len(values))
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			key := strings.ToLower(item)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			merged = append(merged, item)
		}
	}
	return strings.Join(merged, ",")
}

// applyAnthropicOAuthCliIdentityHeaders 对齐 applyAnthropicOAuthCliIdentityHeaders
// （anthropic/driver.ts:278-292；探针 probe.go:423-433 逐值一致）。
func applyAnthropicOAuthCliIdentityHeaders(headers http.Header) {
	identityHeaders := []struct{ Name, Value string }{
		{"User-Agent", upstreamidentity.EffectiveClaudeCodeUserAgent()},
		{"X-Stainless-Lang", "js"},
		{"X-Stainless-Package-Version", "0.94.0"},
		{"X-Stainless-Os", "Linux"},
		{"X-Stainless-Arch", "arm64"},
		{"X-Stainless-Runtime", "node"},
		{"X-Stainless-Runtime-Version", "v24.3.0"},
		{"X-Stainless-Retry-Count", "0"},
		{"X-Stainless-Timeout", "600"},
		{"X-App", "cli"},
		{"Anthropic-Dangerous-Direct-Browser-Access", "true"},
	}
	for _, header := range identityHeaders {
		headers.Set(header.Name, header.Value)
	}
}

// geminiOAuthClientHeaderAllowlist 对齐 commonOfficialOAuthHeaderNames +
// geminiOAuthCliHeaderNames（header-policy.ts:80-108）：google_oauth 账户按
// 'gemini_cli' 档案正向白名单复制客户端头（copyOfficialOAuthClientRequestHeaders）。
var geminiOAuthClientHeaderAllowlist = []string{
	"Accept", "Accept-Language", "Content-Type", "Idempotency-Key", "User-Agent",
	"Api-Revision", "X-Gemini-Api-Privileged-User-Id", "X-Goog-Api-Client",
	"X-Vertex-Ai-Llm-Request-Type", "X-Vertex-Ai-Llm-Shared-Request-Type",
}

// applyGeminiUpstreamAuthHeaders 对齐 Node gemini/driver.ts:164-174 +
// 探针 probe.go:436-461：google_oauth 账户删 x-goog-api-key、改 Bearer 授权、
// 可选 x-goog-user-project 并应用 gemini_cli 正向白名单；其余（api_key 等）
// 维持 x-goog-api-key。
func applyGeminiUpstreamAuthHeaders(headers http.Header, account gatewaydispatch.AccountCandidate, credential string) {
	if account.Type != "google_oauth" {
		if credential != "" {
			headers.Set("X-Goog-Api-Key", credential)
		}
		return
	}
	filterGeminiOAuthClientHeaders(headers)
	if credential != "" {
		headers.Set("Authorization", "Bearer "+credential)
	}
	if project := accountCredentialText(account, "quota_project_id"); project != "" {
		headers.Set("X-Goog-User-Project", project)
	}
}

// filterGeminiOAuthClientHeaders 对齐 copyOfficialOAuthClientRequestHeaders
// （header-policy.ts:119-149）：仅保留白名单头。
func filterGeminiOAuthClientHeaders(headers http.Header) {
	allowed := make(map[string]struct{}, len(geminiOAuthClientHeaderAllowlist))
	for _, name := range geminiOAuthClientHeaderAllowlist {
		allowed[http.CanonicalHeaderKey(name)] = struct{}{}
	}
	for name := range headers {
		if _, ok := allowed[name]; !ok {
			headers.Del(name)
		}
	}
}

// accountCredentialText 读取账户凭据中的文本字段（等价探针 credentialText）。
func accountCredentialText(account gatewaydispatch.AccountCandidate, key string) string {
	if account.Credentials == nil {
		return ""
	}
	value, ok := account.Credentials[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(value)
}

// geminiAccountUsesCodeAssistRuntime 对齐 usesGeminiCodeAssistRuntime
// （code-assist-runtime.ts:40-48）：google_oauth 账户 oauth_type 为
// code_assist / google_one，或 oauth_type 缺省但配置了 project_id（legacy
// Code Assist 凭据）时走 Code Assist 包装运行时。
func geminiAccountUsesCodeAssistRuntime(account gatewaydispatch.AccountCandidate) bool {
	if account.Type != "google_oauth" {
		return false
	}
	oauthType := strings.ToLower(accountCredentialText(account, "oauth_type"))
	switch oauthType {
	case "code_assist", "google_one":
		return true
	case "":
		return accountCredentialText(account, "project_id") != ""
	default:
		return false
	}
}

// isGeminiCodeAssistGenerationRequest 对齐 isGeminiCodeAssistGenerationRequest
// （gemini/driver.ts，剔除跨协议 mapping 桥分支）：仅原生 generateContent 与
// streamGenerateContent 请求可走 Code Assist 流式端点。
func isGeminiCodeAssistGenerationRequest(req *gatewaypreauth.GatewayRequest) bool {
	if req == nil || !gatewaygemini.IsNativeRequest(req.HTTP) {
		return false
	}
	family := gatewaygemini.EndpointFamilyFromPath(gatewaygemini.RequestPathAndQuery(req.HTTP))
	return family == gatewaygemini.EndpointFamilyGenerateContent ||
		family == gatewaygemini.EndpointFamilyStreamGenerateContent
}

// geminiCodeAssistUpstreamURL 对齐 geminiCodeAssistStreamUrl
// （code-assist-runtime.ts:16-18）：恒定 /v1internal:streamGenerateContent?alt=sse
// 流式端点；base 取账户 base_url（探针 buildUpstreamURL 同一取值来源）。
func geminiCodeAssistUpstreamURL(baseURL string) string {
	return strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/v1internal:streamGenerateContent?alt=sse"
}

// geminiModelMappedUpstreamURL 对齐 buildGeminiUpstreamUrl +
// geminiGenerateContentModelMappedUpstreamPathAndQuery
// （gateway/protocols/openai-v1/model-mapping.ts:228-232）：剥掉 models/
// 前缀并编码路径段后，按下游流式标志选拡作与 alt=sse 查询，路径重写交给
// gatewaygemini.BuildUpstreamURL 的 base 归一（/v1beta 去重等）。
func geminiModelMappedUpstreamURL(baseURL string, req *gatewaypreauth.GatewayRequest, upstreamModel string) (string, error) {
	model := strings.TrimPrefix(strings.TrimSpace(upstreamModel), "models/")
	if model == "" {
		return "", fmt.Errorf("gemini 模型映射缺少上游模型")
	}
	action := "generateContent"
	stream := false
	if gatewaypreauth.RequestStream(req) {
		action = "streamGenerateContent"
		stream = true
	}
	// encodeURIComponent 对整段编码（含 /）；PathEscape 保留 /，显式替换对齐。
	segment := strings.ReplaceAll(url.PathEscape(model), "/", "%2F")
	return gatewaygemini.BuildUpstreamURL(baseURL, "/v1beta/models/"+segment+":"+action, stream)
}

// clientUpstreamBody returns the serialized upstream body (the gateway body
// pipeline cache when present, otherwise the raw body).
func clientUpstreamBody(req *gatewaypreauth.GatewayRequest) []byte {
	if req.Body != nil && req.Body.UpstreamBodyCache != nil && len(req.Body.UpstreamBodyCache.PassthroughBody) > 0 {
		return req.Body.UpstreamBodyCache.PassthroughBody
	}
	if req.Body != nil && len(req.Body.RawBody) > 0 {
		return req.Body.RawBody
	}
	return nil
}

// isCodexOAuthAccount 判定账户是否走 GPT/Codex OAuth 归一化装配：oauth +
// openai 协议 + 供应商资格（gatewaydispatch.CodexOAuthVendorEligible）。
// 供应商边界（xAI 账号接入文档口径）：已知非 gpt 供应商的 openai 协议
// OAuth 账户（如 xAI Grok OAuth，协议码同为 openai）不得进入本分支的
// Codex 头装配与 body 归一化，保持原样透传 + Grok CLI 身份头口径。
func isCodexOAuthAccount(account gatewaydispatch.AccountCandidate) bool {
	return account.Type == "oauth" &&
		normalizeProtocol(account.ProtocolCode) == driverProtocolOpenAI &&
		gatewaydispatch.CodexOAuthVendorEligible(account.VendorCode)
}

// codexAccountOf 裁剪运行时账户候选为 codex 归一化输入；VendorCode 随
// 请求覆盖 hook 进入供应商感知值域断言（gpt 专属枚举只对 gpt 账户生效，
// 其它供应商的值域由模型目录能力门决定）。
func codexAccountOf(account gatewaydispatch.AccountCandidate) gatewaydispatch.OpenAIOAuthCodexAccount {
	return gatewaydispatch.OpenAIOAuthCodexAccount{
		ID:          account.ID,
		APIKey:      account.APIKey,
		VendorCode:  account.VendorCode,
		Credentials: account.Credentials,
	}
}

func codexIdentityOf(account gatewaydispatch.AccountCandidate) gatewaydispatch.OpenAIOAuthCodexIdentity {
	return gatewaydispatch.OpenAIOAuthCodexIdentity{
		SystemAccountID: account.SystemAccountID,
		APIKeyID:        account.ID,
		GroupID:         deref(account.BoundGroupID),
	}
}

// requestEndpointFamilyOf derives the wire family for the gpt account override
// chain from the canonical path vocabulary; unknown paths keep the historical
// chat_completions default (override 白名单随后只放行 chat/responses/
// anthropic_messages/gemini 两族)。
func requestEndpointFamilyOf(pathAndQuery string) string {
	if family := gatewayrouting.EndpointFamilyFromPath("", pathAndQuery); family != "" {
		return family
	}
	return gatewayopenai.FamilyChatCompletions
}

func normalizeProtocol(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// openAIModelMappingsOf converts the runtime-cache mapping rows onto the
// openai mapping rows (identical field vocabulary, pointer Enabled; 映射源与
// 目标支持项的模式字段随行投影，空值按 exact 由解析层归一).
func openAIModelMappingsOf(mappings []gatewayruntimecache.AccountModelMapping) []gatewayopenai.AccountModelMapping {
	out := make([]gatewayopenai.AccountModelMapping, 0, len(mappings))
	for _, mapping := range mappings {
		enabled := mapping.Enabled
		out = append(out, gatewayopenai.AccountModelMapping{
			SourceModel:            mapping.SourceModel,
			SourceMatchMode:        mapping.SourceMatchMode,
			SourceEndpointFamily:   mapping.SourceEndpointFamily,
			UpstreamModel:          mapping.UpstreamModel,
			UpstreamMatchMode:      mapping.UpstreamMatchMode,
			UpstreamEndpointFamily: mapping.UpstreamEndpointFamily,
			Enabled:                &enabled,
			RuntimeSource:          deref(mapping.RuntimeSource),
			RuntimeRouteRuleID:     deref(mapping.RuntimeRouteRuleID),
		})
	}
	return out
}

// openAIModelResolutionAccountOf 把派发候选投影为 §6.4 解析输入（账户支持项
// exact/prefix 两组 + 映射行全集）；构造/记账/冻结/能力链共用同一解析输入。
func openAIModelResolutionAccountOf(account gatewaydispatch.AccountCandidate) *gatewayopenai.RuntimeAccount {
	return &gatewayopenai.RuntimeAccount{
		SupportedModels:   account.SupportedModels,
		SupportedPatterns: account.SupportedPatterns,
		ModelMappings:     openAIModelMappingsOf(account.ModelMappings),
	}
}

// openAIModelMappingSourceOf 按 MappingIndex 回查命中映射行的源声明（越界回空）。
func openAIModelMappingSourceOf(account gatewaydispatch.AccountCandidate, index int) string {
	if index < 0 || index >= len(account.ModelMappings) {
		return ""
	}
	return account.ModelMappings[index].SourceModel
}

func containsTrimmed(values []string, target string) bool {
	target = strings.TrimSpace(target)
	for _, value := range values {
		if strings.TrimSpace(value) == target {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// D-99（BUG-0175）：openai-v1 api-key-client-compatibility
// （gateway/protocols/openai-v1/api-key-client-compatibility.ts 全量移植）。
// codex_responses 客户端 + POST /responses 的 api_key 账户：上游 body 强制
// 规范化为 Codex Responses 形态，SSE 强制开启。
// ---------------------------------------------------------------------------

// shouldForceOpenAICodexResponsesSse mirrors shouldForceOpenAICodexResponsesSse.
func shouldForceOpenAICodexResponsesSse(req *gatewaypreauth.GatewayRequest, requestClientCompatibility string) bool {
	return strings.EqualFold(requestClientCompatibility, "codex_responses") &&
		isOpenAIResponsesPostRequestForCompatibility(req)
}

// isOpenAIResponsesPostRequest mirrors isOpenAIResponsesPostRequest.
func isOpenAIResponsesPostRequestForCompatibility(req *gatewaypreauth.GatewayRequest) bool {
	if req == nil || req.MethodUpper() != "POST" {
		return false
	}
	path := gatewaypreauth.RequestPathWithoutQuery(req)
	return chainStripGatewayVersionPrefix(path) == "/responses"
}

// chainStripGatewayVersionPrefix mirrors the Node ^\/v1(?=\/|$) path
// normalization used by the openai-v1 route helpers.
func chainStripGatewayVersionPrefix(path string) string {
	for _, prefix := range []string{"/v1/", "/v1beta/"} {
		if strings.HasPrefix(path, prefix) {
			return path[len(prefix)-1:]
		}
	}
	if path == "/v1" || path == "/v1beta" {
		return "/"
	}
	return path
}

// buildOpenAIClientCompatibilityBody mirrors buildOpenAIClientCompatibilityBody:
// nil when the request is not a codex_responses /responses POST.
func (d *chainProviderDriver) buildOpenAIClientCompatibilityBody(req *gatewaypreauth.GatewayRequest, requestClientCompatibility string) ([]byte, error) {
	if !shouldForceOpenAICodexResponsesSse(req, requestClientCompatibility) {
		return nil, nil
	}
	body, err := parseOpenAIClientCompatibilityJSONObject(req)
	if err != nil {
		return nil, err
	}
	modelOverride := d.compatibilityModelOverride(req)
	if modelOverride != "" {
		body["model"] = modelOverride
	}
	applyCodexResponsesCompatibility(body)
	gatewaydispatch.NormalizeOpenAICodexResponsesLiteBody(body, stringValueOrEmpty(body["model"]), nil)
	// body 为 json.Unmarshal 产物加纯 JSON 值注入，Marshal 恒成功（w2 登记）。
	encoded, _ := json.Marshal(body)
	return encoded, nil
}

// compatibilityModelOverride mirrors options.modelOverride at the caller: the
// resolved upstream model wins, otherwise the request model.
func (d *chainProviderDriver) compatibilityModelOverride(req *gatewaypreauth.GatewayRequest) string {
	if req == nil {
		return ""
	}
	if requested, ok := gatewaypreauth.RequestModel(req); ok {
		return strings.TrimSpace(requested)
	}
	return ""
}

func stringValueOrEmpty(value any) string {
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text)
	}
	return ""
}

// parseOpenAIClientCompatibilityJSONObject mirrors
// parseOpenAIClientCompatibilityJsonBody.
func parseOpenAIClientCompatibilityJSONObject(req *gatewaypreauth.GatewayRequest) (map[string]any, error) {
	if req == nil {
		return map[string]any{}, nil
	}
	if parsed := req.ParsedJSONObjectBody(); parsed != nil {
		object := make(map[string]any, len(parsed))
		for key, value := range parsed {
			object[key] = value
		}
		return object, nil
	}
	if state := req.BodyState(); state != nil && state.JSONParseStatus == gatewaybody.JSONParseStatusInvalidJSON {
		return nil, fmt.Errorf("Codex Responses 请求形态要求请求体是有效的 JSON 对象")
	}
	rawBody := clientUpstreamBody(req)
	if len(rawBody) == 0 {
		return map[string]any{}, nil
	}
	var parsed any
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return nil, fmt.Errorf("Codex Responses 请求形态要求请求体是有效的 JSON 对象")
	}
	object, ok := parsed.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("Codex Responses 请求形态要求请求体是 JSON 对象")
	}
	cloned := make(map[string]any, len(object))
	for key, value := range object {
		cloned[key] = value
	}
	return cloned, nil
}

// applyCodexResponsesCompatibility mirrors applyCodexResponsesCompatibility
// (non-strict account test requests: the gateway path never preserves the
// output budget).
func applyCodexResponsesCompatibility(body map[string]any) {
	if text, ok := body["input"].(string); ok {
		body["input"] = []any{
			map[string]any{
				"type": "message",
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_text", "text": text},
				},
			},
		}
	} else if items, ok := body["input"].([]any); ok {
		body["input"] = normalizeCodexResponsesInputItems(items)
	}
	if _, has := body["instructions"]; !has {
		body["instructions"] = ""
	}
	_, toolsIsArray := body["tools"].([]any)
	if !toolsIsArray {
		if _, has := body["tools"]; has {
			body["tools"] = []any{}
		} else if !codexResponsesInputHasAdditionalTools(body["input"]) {
			body["tools"] = []any{}
		}
	}
	if _, ok := body["tool_choice"].(string); !ok {
		if _, ok := body["tool_choice"].(map[string]any); !ok {
			body["tool_choice"] = "auto"
		}
	}
	gatewaydispatch.NormalizeOpenAICodexBuiltinTools(body)
	if _, ok := body["parallel_tool_calls"].(bool); !ok {
		body["parallel_tool_calls"] = true
	}
	body["stream"] = true
	body["store"] = false
	body["include"] = ensureCodexResponsesReasoningEncryptedContent(body["include"])
	delete(body, "max_output_tokens")
	delete(body, "max_completion_tokens")
	delete(body, "temperature")
	delete(body, "top_p")
	delete(body, "context_management")
	delete(body, "truncation")
	delete(body, "user")
}

func codexResponsesInputHasAdditionalTools(value any) bool {
	items, ok := value.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		if record, ok := item.(map[string]any); ok && record["type"] == "additional_tools" {
			return true
		}
	}
	return false
}

func ensureCodexResponsesReasoningEncryptedContent(value any) []any {
	include := []any{}
	if items, ok := value.([]any); ok {
		for _, item := range items {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				include = append(include, text)
			}
		}
	}
	for _, item := range include {
		if text, ok := item.(string); ok && text == "reasoning.encrypted_content" {
			return include
		}
	}
	return append(include, "reasoning.encrypted_content")
}

func normalizeCodexResponsesInputItems(items []any) []any {
	output := make([]any, 0, len(items))
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok || record["role"] != "system" {
			output = append(output, item)
			continue
		}
		converted := make(map[string]any, len(record)+1)
		for key, value := range record {
			converted[key] = value
		}
		converted["role"] = "developer"
		output = append(output, converted)
	}
	return output
}

// applyOpenAIClientCompatibilityHeaders mirrors applyOpenAIClientCompatibilityHeaders.
// forced carries the caller's shouldForceOpenAICodexResponsesSse verdict (the
// compatibility body path only runs when forced).
func applyOpenAIClientCompatibilityHeaders(headers http.Header, req *gatewaypreauth.GatewayRequest, modelOverride string, forced bool) {
	if !forced {
		return
	}
	if headers == nil {
		return
	}
	if gatewaydispatch.IsOpenAICodexClientHeaders(headers) {
		return
	}
	headers.Set("Accept", "text/event-stream")
	headers.Set("Content-Type", "application/json")
	if modelOverride == "" {
		if requested, ok := gatewaypreauth.RequestModel(req); ok {
			modelOverride = requested
		}
	}
	gatewaydispatch.NormalizeOpenAICodexClientHeaders(headers, modelOverride)
}

// gptRequestOverrideEndpointFamily mirrors gptRequestOverrideEndpointFamily:
// the override wire family is the mapping upstream family, falling back to the
// request family, and limited to the override wire vocabulary
// (chat_completions / responses / anthropic_messages /
// gemini_generate_content; B-6 wire 分支补齐时扩展了跨协议两族).
func gptRequestOverrideEndpointFamily(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate, mapping *gatewayproto.ResolvedModelMapping) string {
	family := ""
	if mapping != nil && mapping.UpstreamEndpointFamily != "" {
		family = mapping.UpstreamEndpointFamily
	} else {
		family = requestEndpointFamilyOf(req.PathAndQuery())
	}
	switch openaicompatcore.NormalizeEndpointFamily(family) {
	case "chat_completions", "responses", "anthropic_messages", "gemini_generate_content", "gemini_stream_generate":
		return openaicompatcore.NormalizeEndpointFamily(family)
	default:
		return ""
	}
}

// geminiSpeechRequest 解析“gemini 账户 + speech 请求”的 adapter 分派四元组
// （M1 同步音频，音频设计 §5；2026-10-17 四值化同构修复——沿
// volcengineSpeechRequest/minimaxSpeechRequest 同一批次语义）。语义分层：
// 非 gemini 协议 / code assist 运行时 / 非 speech 路径 / adapter 注册缺失 →
// ok=false（非本 provider 的请求，保持既有语义）；请求体非 JSON 对象或
// ParseSpeechRequest 失败（voice 必填缺失等 L1 面）→ 返回校验错误—— capability
// 链对 speech 路径豁免 native 门（gatewayRequestCapabilityMismatchReasonFor
// 的 IsSpeechPath 豁免臂），静默 false 会把参数错误送通用透传链打向
// generativelanguage 404 后伪装成 503 可重试上游故障（与 volcengine 修复前
// 同病，契约 §5.1/§9.2 分派语义同款）。SpeechIR 从请求体解析（模型映射面
// M1 不介入：请求模型直达上游；账户 canonical 拼写优先），metadata 扩展包
// 由 ParseSpeechRequest 统一投影进 SpeechRequest.Metadata（gemini TTS
// BuildRequest 合并进 generateContent 报文，设计 §5.1）。
func (d *chainProviderDriver) geminiSpeechRequest(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) (gatewaymedia.SpeechAdapter, gatewaymedia.SpeechRequest, bool, error) {
	if req == nil || req.HTTP == nil {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	if normalizeProtocol(account.ProtocolCode) != driverProtocolGemini {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	if geminiAccountUsesCodeAssistRuntime(account) {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	if !gatewaymedia.IsSpeechPath(req.PathAndQuery()) {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	adapter := gatewaymedia.SpeechAdapterForProvider("gemini")
	if adapter == nil {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	body := req.ParsedJSONObjectBody()
	if body == nil {
		body = d.materializedParsedJSONObjectBody(req)
	}
	if body == nil {
		return nil, gatewaymedia.SpeechRequest{}, false, gatewaymediaSpeechBodyValidationError()
	}
	ir, err := gatewaymedia.ParseSpeechRequest(body)
	if err != nil {
		return nil, gatewaymedia.SpeechRequest{}, false, geminiSpeechAdapterBoundaryError(err)
	}
	if canonical := canonicalAccountModel(req, account); canonical != "" {
		ir.Model = canonical
	}
	return adapter, ir, true, nil
}

// gatewaymediaSpeechBodyValidationError 构造「speech 请求体不是 JSON 对象」
// 的本地 400 校验错误（volcengine/minimax/gemini 三个 speech 分派判定共用
// 语义；文案与 gatewaymedia.ParseSpeechRequest 的 nil 分支一致）。
func gatewaymediaSpeechBodyValidationError() error {
	return gatewaypreauth.NewGatewayRequestValidationError("语音合成请求体必须是 JSON 对象")
}

// geminiSpeechAdapterBoundaryError 把 speech adapter 的能力边界错误（契约
// §5.1 定稿：response_format 非 pcm → 拒绝，零转码）包装为请求侧 400 语义：
// GatewayRequestValidationError 沿 dispatch 错误通路（非账户级 validation
// rethrow）到达 HandleGatewayRequestKnownErrorResponse，按 invalid_request_
// error 契约渲染客户端 400；不包装则会落入 503"上游暂时不可用"契约，把
// 客户端参数错误误报成上游故障。M3 起 minimax t2a_v2 的能力边界错误
// （response_format 词表外 / speed 超厂商区间 0.5–2.0，契约 §8.2/§2.4 规则 2）
// 复用同一包装语义。
func geminiSpeechAdapterBoundaryError(err error) error {
	if err == nil {
		return nil
	}
	var validation *gatewaypreauth.GatewayRequestValidationError
	if errors.As(err, &validation) {
		return err
	}
	if errors.Is(err, gatewaymedia.ErrMetadataReservedField) {
		return chainMediaParamValidationError(err)
	}
	return gatewaypreauth.NewGatewayRequestValidationError(err.Error())
}

// minimaxSpeechRequest 解析"minimax 账户 + speech 请求"的 adapter 分派
// 三元组（M3 同步音频，契约 §8.2）。ok=false 表示本请求不走 minimax adapter
// （openai 族直连透传或其它 provider：providerCode 非 minimax / 路径非
// speech / adapter 注册缺失，保持既有"非本 provider"语义）。error 返回承载
// 分派语义（与 volcengineSpeechRequest 同根因同构修复，2026-10-17 实测回填
// 批）：minimax 账户 + speech 路径成立后，请求体不是 JSON 对象、或 JSON
// 对象经 ParseSpeechRequest 校验失败（voice/model/input 必填缺失等 L1 面）、
// 或 metadata 形态非法 → GatewayRequestValidationError（400
// invalid_gateway_request，消息透传校验原文）——不得静默 ok=false 落 openai
// 通用透传链，否则参数错误会被送上游 /v1/audio/speech 404 后以 503
// upstream_retryable_error 伪装（minimax 官方语音面是 /v1/t2a_v2，透传链
// URL 本就打不中）。SpeechIR 从请求体解析（模型映射面不介入：请求模型直达
// 上游；账户 canonical 拼写优先）；metadata 扩展包由 ParseSpeechRequest
// 统一投影进 SpeechRequest.Metadata（vol/pitch 等厂商个例参数，设计 §5.1）。
func (d *chainProviderDriver) minimaxSpeechRequest(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) (gatewaymedia.SpeechAdapter, gatewaymedia.SpeechRequest, bool, error) {
	if req == nil || req.HTTP == nil {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	if chainNormalizeProviderToken(account.VendorCode) != "minimax" {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	if !gatewaymedia.IsSpeechPath(req.PathAndQuery()) {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	adapter := gatewaymedia.SpeechAdapterForProvider("minimax")
	if adapter == nil {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	body := req.ParsedJSONObjectBody()
	if body == nil {
		body = d.materializedParsedJSONObjectBody(req)
	}
	if body == nil {
		return nil, gatewaymedia.SpeechRequest{}, false, gatewaypreauth.NewGatewayRequestValidationError(
			"语音合成请求体必须是 JSON 对象")
	}
	ir, err := gatewaymedia.ParseSpeechRequest(body)
	if err != nil {
		return nil, gatewaymedia.SpeechRequest{}, false, geminiSpeechAdapterBoundaryError(err)
	}
	if canonical := canonicalAccountModel(req, account); canonical != "" {
		ir.Model = canonical
	}
	return adapter, ir, true, nil
}

// volcengineSpeechRequest 解析"volcengine 账户 + speech 请求"的 adapter 分派
// 三元组（M6 同步音频，契约 §9.2）。ok=false 表示本请求不走火山 TTS adapter
// （openai 族直连透传或其它 provider：providerCode 非 volcengine / 路径非
// speech / adapter 注册缺失，保持既有"非本 provider"语义）。error 返回承载
// 分派语义（契约 §9.2，2026-10-17 实测回填批）：volcengine 账户 + speech
// 路径成立后，请求体不是 JSON 对象、或 JSON 对象经 ParseSpeechRequest 校验
// 失败（voice/model/input 必填缺失等 L1 面）、或 metadata 形态非法
// → GatewayRequestValidationError（400 invalid_gateway_request，消息透传
// 校验原文）——不得静默 ok=false 落 openai 通用透传链，否则参数错误会被
// BuildUpstreamURL(base, /v1/audio/speech) 送上游 404 后以 503
// upstream_retryable_error 伪装（错误语义与可重试性双重错乱）。
// SpeechIR 从请求体解析（模型映射面不介入：请求模型直达上游；账户 canonical
// 拼写优先）；metadata 扩展包由 ParseSpeechRequest 统一投影进
// SpeechRequest.Metadata（emotion 等厂商个例参数，设计 §5.1）。
// 语音凭据（speech_token 单值）不在此分支承载——由
// chainVolcengineSpeechCredentials 在 URL/parts 两个消费点先行校验注入。
func (d *chainProviderDriver) volcengineSpeechRequest(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) (gatewaymedia.SpeechAdapter, gatewaymedia.SpeechRequest, bool, error) {
	if req == nil || req.HTTP == nil {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	if chainNormalizeProviderToken(account.VendorCode) != "volcengine" {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	if !gatewaymedia.IsSpeechPath(req.PathAndQuery()) {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	adapter := gatewaymedia.SpeechAdapterForProvider("volcengine")
	if adapter == nil {
		return nil, gatewaymedia.SpeechRequest{}, false, nil
	}
	body := req.ParsedJSONObjectBody()
	if body == nil {
		body = d.materializedParsedJSONObjectBody(req)
	}
	if body == nil {
		return nil, gatewaymedia.SpeechRequest{}, false, gatewaypreauth.NewGatewayRequestValidationError(
			"语音合成请求体必须是 JSON 对象")
	}
	ir, err := gatewaymedia.ParseSpeechRequest(body)
	if err != nil {
		return nil, gatewaymedia.SpeechRequest{}, false, geminiSpeechAdapterBoundaryError(err)
	}
	if canonical := canonicalAccountModel(req, account); canonical != "" {
		ir.Model = canonical
	}
	return adapter, ir, true, nil
}

// volcengineTranscriptionRequest 解析"volcengine 账户 + 同步转写请求"的
// adapter 规范输入（对外 /v1/audio/transcriptions，multipart 文件）。仅
// 登记了 audio_transcription_json 的 openspeech 账户命中；ark 账户与其它
// provider 保持既有透传语义（ok=false）。命中后请求体缺失/非 multipart/
// 缺 model/file/不支持的音频格式均为请求侧 400，不落通用透传链送上游 404。
// 翻译面（/v1/audio/translations）当前无上游对应能力，显式 400。
func (d *chainProviderDriver) volcengineTranscriptionRequest(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) (*gatewaymedia.TranscriptionRequest, bool, error) {
	if req == nil || req.HTTP == nil {
		return nil, false, nil
	}
	if chainNormalizeProviderToken(account.VendorCode) != "volcengine" {
		return nil, false, nil
	}
	if !containsTrimmedString(account.SupportedEndpointModes, "audio_transcription_json") {
		return nil, false, nil
	}
	endpoint, endpointOK := gatewaymedia.AudioEndpointPath(req.PathAndQuery())
	if !endpointOK {
		return nil, false, nil
	}
	switch endpoint {
	case "/audio/translations":
		return nil, false, gatewaypreauth.NewGatewayRequestValidationError(
			"火山 openspeech 同步语音面只支持 /v1/audio/transcriptions，不支持 /v1/audio/translations")
	case "/audio/transcriptions":
	default:
		return nil, false, nil
	}
	if req.Body == nil || len(req.Body.RawBody) == 0 {
		return nil, false, gatewaypreauth.NewGatewayRequestValidationError("语音转写请求体不能为空")
	}
	contentType := req.Header("Content-Type")
	if req.Body.State != nil && req.Body.State.ContentType != "" {
		contentType = req.Body.State.ContentType
	}
	if !strings.HasPrefix(strings.ToLower(contentType), "multipart/form-data") {
		return nil, false, gatewaypreauth.NewGatewayRequestValidationError("语音转写请求必须是 multipart/form-data")
	}
	model, ok := gatewaybody.ExtractMultipartAudioModel(req.Body.RawBody, contentType, endpoint)
	if !ok {
		return nil, false, gatewaypreauth.NewGatewayRequestValidationError("语音转写请求缺少 model 表单字段")
	}
	file, partType, filename, ok := gatewaybody.ExtractMultipartFilePartInfo(req.Body.RawBody, contentType, "file")
	if !ok || len(file) == 0 {
		return nil, false, gatewaypreauth.NewGatewayRequestValidationError("语音转写请求缺少 file 文件字段")
	}
	audioFormat, formatErr := gatewaymedia.VolcASRSyncAudioFormat(partType, filename)
	if formatErr != nil {
		return nil, false, geminiSpeechAdapterBoundaryError(formatErr)
	}
	responseFormat, _ := gatewaybody.ExtractMultipartAudioResponseFormat(req.Body.RawBody, contentType, endpoint)
	language, _ := gatewaybody.ExtractMultipartAudioLanguage(req.Body.RawBody, contentType, endpoint)
	if canonical := canonicalAccountModel(req, account); canonical != "" {
		model = canonical
	}
	return &gatewaymedia.TranscriptionRequest{
		Model:          model,
		Audio:          file,
		AudioFormat:    audioFormat,
		Filename:       filename,
		ResponseFormat: responseFormat,
		Language:       language,
	}, true, nil
}

// glmSpeechUpstreamPathOf 把 glm 账户的同步音频请求路径产出为 v2 opPath
// （契约 §7.2：{base}/audio/speech|transcriptions|translations——CogVideo
// §7.1 同根先例；opPath 不含版本段，/api/paas/v4 通用根由账户 base_url
// 版本根承载）。ok=false 表示非同步音频端点（chat/videos 等
// 维持既有归一）。
func glmSpeechUpstreamPathOf(req *gatewaypreauth.GatewayRequest) (string, bool) {
	if req == nil || req.HTTP == nil {
		return "", false
	}
	suffix, ok := gatewaymedia.AudioEndpointPath(req.PathAndQuery())
	if !ok {
		return "", false
	}
	// v2 直拼：opPath 不含版本段，/api/paas/v4 通用根由账户 base_url 承载。
	return suffix, true
}

// glmSpeechUpstreamBody 构造 glm 账户 speech 请求的上游 body（M6，契约
// §7.2 透传语义）：openai 形态报文原样透传，唯一改写是 metadata 扩展包
// 只新增进顶层（不覆盖既有路径；ref_audio/ref_text 声音复刻扩展），并剥除网关私有的
// metadata 通道键与已退役的 provider_options（设计 §5.1：扩展通道不是
// 上游参数）。
// ok=false 表示维持通用透传：非 glm 账户、非 speech 路径、body 非 JSON 对象
// 或未携带扩展参数（字节级透传不改写）。
func (d *chainProviderDriver) glmSpeechUpstreamBody(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) ([]byte, bool, error) {
	if req == nil || req.HTTP == nil {
		return nil, false, nil
	}
	if chainNormalizeProviderToken(account.VendorCode) != "glm" {
		return nil, false, nil
	}
	if !gatewaymedia.IsSpeechPath(req.PathAndQuery()) {
		return nil, false, nil
	}
	body := req.ParsedJSONObjectBody()
	if body == nil {
		body = d.materializedParsedJSONObjectBody(req)
	}
	if body == nil {
		return nil, false, nil
	}
	metadata, optionsErr := chainMediaMetadataOf(body, gatewaymedia.SpeechMetadataReserved)
	if optionsErr != nil {
		return nil, false, optionsErr
	}
	if len(metadata) == 0 {
		return nil, false, nil
	}
	// 先剥除已退役的顶层 provider_options（设计 §5.1：旧客户端携带时不发往
	// 上游），再合并 metadata——避免 metadata 内同名的厂商键被连带删除。
	base := make(map[string]any, len(body))
	for key, value := range body {
		if key == gatewaymedia.RetiredProviderOptionsKey {
			continue
		}
		base[key] = value
	}
	merged, mergeErr := gatewaymedia.MergeMetadata(base, metadata)
	if mergeErr != nil {
		return nil, false, mergeErr
	}
	delete(merged, gatewaymedia.MetadataKey)
	encoded, err := json.Marshal(merged)
	if err != nil {
		return nil, false, fmt.Errorf("编码 GLM 语音请求体失败: %w", err)
	}
	return encoded, true, nil
}

// chainVolcengineSpeechCredentialMismatchReason 把「火山账户声明了语音域端点
// 但缺少 speech_token」判为能力不匹配（2026-11-06 深挖复审 F2）。该账户对
// 语音请求本就不具备能力；只在派发后校验会让缺凭据账户作为候选把整组拖入
// 终态 400，同组健康账户也接不到请求。候选过滤阶段剔除后，全池仅剩缺凭据
// 账户时仍以 speech_credentials_missing 错误码终态说明原因。
func chainVolcengineSpeechCredentialMismatchReason(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) string {
	if req == nil || chainNormalizeProviderToken(account.VendorCode) != "volcengine" {
		return ""
	}
	if !chainRequestNeedsVolcengineSpeechCredential(req) {
		return ""
	}
	if accountCredentialText(account, "speech_token") != "" {
		return ""
	}
	return chainSpeechCredentialsMissingErrorCode
}

// chainRequestNeedsVolcengineSpeechCredential 报告请求是否落在火山语音域
// （同步 TTS/STT 或长音频任务创建）；视频/图像/对话请求不需要 speech_token。
func chainRequestNeedsVolcengineSpeechCredential(req *gatewaypreauth.GatewayRequest) bool {
	path := req.PathAndQuery()
	if gatewaymedia.IsSpeechPath(path) || gatewaymedia.IsTranscriptionPath(path) {
		return true
	}
	return chainIsAudioJobCreateRequest(req)
}

// chainVolcengineSpeechCredentials 提取火山语音凭据（契约 §9.2，2026-10-17
// 迁移批：单值 speech_token = 新版语音控制台 API Key，与账户 ark API Key
// 独立——语音服务域 openspeech.bytedance.com 的鉴权面；旧版语音应用
// appid+token 双值随旧端点 /api/v3/tts 404 下线一并废弃，speech_appid 退役
// 为可选遗留键不再消费）。缺失返回
// GatewayRequestValidationError（code speech_credentials_missing / 400 /
// invalid_request_error）：凭据缺失是确定性账户配置缺位，不是可重试的上游
// 临时故障——裸 error 会沿两条消费点通路落入未预期异常渲染（503
// upstream_retryable_error + gateway_request_unexpected_error 日志），把配置
// 错误伪装成上游故障。包装后 URL/parts 两消费点同语义：dispatch 错误分类
// 对非账户级 validation rethrow 直接终态上抛（不进候选切换），由
// HandleGatewayRequestKnownErrorResponse 按已知错误渲染 400；成功路径零改动。
func chainVolcengineSpeechCredentials(account gatewaydispatch.AccountCandidate) (string, error) {
	token := accountCredentialText(account, "speech_token")
	if token == "" {
		return "", gatewaypreauth.NewGatewayRequestValidationError(
			fmt.Sprintf("账户 %s 缺少火山语音凭据（speech_token = 新版语音控制台 API Key），不能承接语音域请求（audio_speech / 长转写 audio_job_*）", account.ID),
			gatewaypreauth.WithValidationErrorCode(chainSpeechCredentialsMissingErrorCode),
			gatewaypreauth.WithValidationErrorStatusCode(http.StatusBadRequest),
		)
	}
	return token, nil
}

// chainSpeechCredentialsMissingErrorCode 是火山语音凭据缺失错误的稳定客户端
// 错误码（网关本地确定性配置错误，非上游错误透传）。
const chainSpeechCredentialsMissingErrorCode = "speech_credentials_missing"

// chainVolcengineSpeechUpstreamBaseURLDefault 是火山同步语音出站的官方服务
// 根（契约 §9.2：openspeech.bytedance.com 语音服务域——与账户 ark base_url
// 无关的 URL 构造特例）。
const chainVolcengineSpeechUpstreamBaseURLDefault = "https://openspeech.bytedance.com"

// chainVolcengineSpeechUpstreamEnv 是把火山语音出站根指向隔离上游的测试
// seam（acceptance E2E 的 gateway 子进程注入；仅测试消费，生产不设置——
// 非功能开关，语音能力恒生效，缺省恒官方根）。
const chainVolcengineSpeechUpstreamEnv = "JUHE_AI_GATEWAY_VOLCENGINE_SPEECH_BASE_URL"

// chainVolcengineSpeechUpstreamURL 拼接火山 TTS 出站 URL：固定语音服务域根
// + adapter 出站路径（2026-10-17 迁移批起为 /api/v3/tts/create；旧
// /api/v3/tts 已 404 下线）。不经账户 base_url（ark 域与语音域是
// 两个服务面），也不走 gatewayopenai.BuildUpstreamURL（语音域版本段
// /api/v3 属固定服务根，非 openai 族版本根直拼面）。
func chainVolcengineSpeechUpstreamURL(path string) string {
	base := strings.TrimSpace(os.Getenv(chainVolcengineSpeechUpstreamEnv))
	if base == "" {
		base = chainVolcengineSpeechUpstreamBaseURLDefault
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return strings.TrimRight(base, "/") + path
}

// chainVolcengineASRUpstreamURL 拼接火山长转写出站 URL：固定语音服务域根 +
// adapter 出站路径（/api/v3/auc/bigmodel/submit|query）。长转写与 TTS 同为
// openspeech.bytedance.com 语音服务域（与账户 ark base_url 无关的 URL 构造
// 特例）——直接复用 chainVolcengineSpeechUpstreamURL 的域根解析与测试 seam
// JUHE_AI_GATEWAY_VOLCENGINE_SPEECH_BASE_URL（语义=语音服务域根，隔离上游
// 指回同实例），不新增第二个域根常量或 seam env；不经账户 base_url、不走
// gatewayopenai.BuildUpstreamURL（/v1 强制补缀契约）——同 TTS 特例。
func chainVolcengineASRUpstreamURL(path string) string {
	return chainVolcengineSpeechUpstreamURL(path)
}

// videoCreateRequest 解析“视频创建请求 + 账户”的 adapter 出站计划（M2 视频，
// 媒体设计 §5/§6；M3 起 openai 与 gemini 两协议族：gemini 经 veo adapter
// 构造 predictLongRunning 报文，契约 §5.2）。ok=false 且 err=nil 表示本请求
// 不是视频创建形态（或请求体不可解析——沿 geminiSpeechRequest 语义，由
// capability/url 链路拒绝）；err 非 nil 是构造失败（参数能力边界 →
// GatewayRequestValidationError 本地 400 不换账户；provider 无视频 adapter →
// 原生错误，能力缺失不静默回退）。
func (d *chainProviderDriver) videoCreateRequest(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) (*chainVideoCreatePlan, error) {
	if req == nil || req.HTTP == nil {
		return nil, nil
	}
	if !chainIsVideoCreateRequest(req) {
		return nil, nil
	}
	protocol := normalizeProtocol(account.ProtocolCode)
	if protocol != driverProtocolOpenAI && protocol != driverProtocolGemini {
		return nil, nil
	}
	if chainVideoAdapterForAccount(account) == nil {
		return nil, fmt.Errorf("账户 %s 的供应商 %s 暂不支持视频生成", account.ID, account.VendorCode)
	}
	body := req.ParsedJSONObjectBody()
	if body == nil {
		body = d.materializedParsedJSONObjectBody(req)
	}
	return chainVideoCreatePlanOf(body, req, account)
}

// audioJobCreateRequest 解析"长音频任务创建请求 + 账户"的 adapter 出站计划
// （M3f，POST /v1/audio/jobs，媒体设计 §4.2/§5；当前仅 openai 协议族——
// paraformer 经 qwen 媒体档案 profile_qwen_openai_v1 承载，gemini 族无长
// 转写 adapter：写侧词表不含 audio_job_*，账户不会进入本分支）。ok=false
// 且 err=nil 表示本请求不是长音频创建形态；err 非 nil 是构造失败（请求体非
// JSON 对象（multipart）或参数能力边界 → GatewayRequestValidationError 本地
// 400 不换账户——multipart 文件输入对任何账户都会重演，契约 §10.2 上游只收
// file_urls、零存储不暂存；provider 无长转写 adapter → 原生错误，能力缺失
// 不静默回退）。
func (d *chainProviderDriver) audioJobCreateRequest(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) (*chainAudioJobCreatePlan, error) {
	if req == nil || req.HTTP == nil {
		return nil, nil
	}
	if !chainIsAudioJobCreateRequest(req) {
		return nil, nil
	}
	if normalizeProtocol(account.ProtocolCode) != driverProtocolOpenAI {
		return nil, nil
	}
	if chainAudioJobAdapterForAccount(account.VendorCode) == nil {
		return nil, fmt.Errorf("账户 %s 的供应商 %s 暂不支持长音频转写", account.ID, account.VendorCode)
	}
	body := req.ParsedJSONObjectBody()
	if body == nil {
		body = d.materializedParsedJSONObjectBody(req)
	}
	return chainAudioJobCreatePlanOf(body, req, account)
}

// ---------------------------------------------------------------------------
// D-155（BUG-0175）：SupportedEndpointModes 派发消费。
// ---------------------------------------------------------------------------

// chainCapabilityDomainMismatchReason 是候选域闸门（五域退役修订，AI 账户上游
// 接口能力设计 §4）：请求域由请求形态派生（gatewaypreauth.RequestCapabilityDomain，
// 与 /v1 入口识别同一归一），账户域 ≠ 请求域时拒绝（reason
// capability_domain_mismatch，对齐 BUG-0325 逐账户 reason 机制）。请求域无法
// 派生（未闸门形态，如 /models、空族）时不做域过滤保持放行；chat 账户的既有
// 声明 mode 过滤（endpoint_mode_unsupported）保留不变，chat-pinned 直取路径
// 目标账户明确、不经本闸门。
func chainCapabilityDomainMismatchReason(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate) string {
	requestDomain := gatewaypreauth.RequestCapabilityDomain(req)
	if requestDomain == "" {
		return ""
	}
	if gatewaydispatch.AccountCapabilityDomain(account) != requestDomain {
		return gatewaydispatch.CapabilityDomainSkipReasonMismatch
	}
	return ""
}

// endpointModeMismatchReason reports the unsupported-endpoint-mode reason for
// one account, or "" when the account serves the request shape. Accounts with
// no explicit mode constraint (nil / empty after runtime normalization) keep
// the unconstrained default semantics.
func (d *chainProviderDriver) endpointModeMismatchReason(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate, requestClientCompatibility string) string {
	if len(account.SupportedEndpointModes) == 0 {
		return ""
	}
	mode, required := d.requiredSupportedEndpointMode(req, account, requestClientCompatibility)
	if !required {
		return ""
	}
	if mode == "" {
		// The request shape carries no gated mode: do not filter.
		return ""
	}
	for _, supported := range account.SupportedEndpointModes {
		if supported == mode {
			return ""
		}
	}
	return "endpoint_mode_unsupported"
}

// requiredSupportedEndpointMode computes the endpoint-mode token this request
// would exercise on the account (bridge mappings remap the vocabulary onto the
// upstream family, mirroring the Node bridge required-mode helpers). The
// second result reports whether a mode verdict exists at all; a false value
// means the account is not filtered by endpoint modes for this request, a
// true value with an empty mode means the request is outside the protocol
// surface (e.g. OAuth gpt accounts only carry Responses) and must be
// eliminated.
func (d *chainProviderDriver) requiredSupportedEndpointMode(req *gatewaypreauth.GatewayRequest, account gatewaydispatch.AccountCandidate, requestClientCompatibility string) (string, bool) {
	if req == nil {
		return "", false
	}
	stream := gatewaypreauth.RequestStream(req)
	// 2026-11-07 跨协议 Responses→Chat 桥退役：映射分支的许可词汇表切换面
	// （Node 各 bridge required-mode helper）随桥删除；唯一保留的跨族形态是
	// Gemini 同族归一 pair 5（source=stream_generate_content →
	// upstream=generate_content），账户按目标族要求 generate_content_sse/json。
	// OAuth 账户不走映射分支（Node gpt driver 的 account.type !== 'oauth'
	// 守卫），保持原生 Responses 语义。
	if account.Type != "oauth" {
		if mapping := d.resolveAccountModelMapping(account, req, requestClientCompatibility); mapping != nil &&
			openaicompatcore.NormalizeEndpointFamily(mapping.SourceEndpointFamily) == openaicompatcore.FamilyGeminiStreamGenerate &&
			openaicompatcore.NormalizeEndpointFamily(mapping.UpstreamEndpointFamily) == openaicompatcore.FamilyGeminiGenerateContent {
			if stream {
				return gatewaypreauth.EndpointModeGenerateContentSSE, true
			}
			return gatewaypreauth.EndpointModeGenerateContentJSON, true
		}
	}
	// codex_responses 客户端的 /responses POST 强制 SSE（D-99），账户必须持有
	// responses_sse；仅无跨族映射账户（对齐 Node driver 映射分支先行语义，
	// BUG-0179）。
	if strings.EqualFold(requestClientCompatibility, "codex_responses") &&
		isOpenAIResponsesPostRequestForCompatibility(req) {
		return gatewaypreauth.EndpointModeResponsesSSE, true
	}
	switch normalizeProtocol(account.ProtocolCode) {
	case driverProtocolAnthropic:
		mode := gatewaypreauth.RequestSupportedEndpointMode(req)
		switch mode {
		case gatewaypreauth.EndpointModeMessagesJSON, gatewaypreauth.EndpointModeMessagesSSE, gatewaypreauth.EndpointModeMessageTokenCounting:
			return mode, true
		default:
			// Non-anthropic shapes on an anthropic account are rejected by the
			// protocol surface check above; no additional mode gate.
			return "", false
		}
	case driverProtocolGemini:
		if geminiAccountUsesCodeAssistRuntime(account) {
			return gatewaypreauth.EndpointModeGenerateContentSSE, true
		}
		return gatewaypreauth.RequestSupportedEndpointMode(req), true
	default:
		// openai 协议面：mode 为空（/models 等未闸门形态）不过滤；oauth 账户
		// 的 chat/images 形态经由账户 responses-only 模式集产生淘汰（Node
		// accountSupportsOpenAIEndpointMode 语义）。
		return gatewaypreauth.RequestSupportedEndpointMode(req), true
	}
}
