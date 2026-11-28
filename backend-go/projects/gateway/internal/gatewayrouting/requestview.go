package gatewayrouting

import (
	"net/url"
	"regexp"
	"strings"
)

// RequestView is the minimal request projection the routing layer consumes.
// It replaces direct express req reads: Method/OriginalURL/Path drive the
// endpoint-family and Gemini path-model extraction (request/metadata.ts,
// protocols/openai-v1/model-mapping.ts gatewayRequestEndpointFamily),
// BodyModel carries the parsed request body model (gateway request body
// state model ?? req.body.model), and EndpointFamilyOverride mirrors
// setGatewayModelMappingSourceEndpointFamilyOverride.
type RequestView struct {
	Method                 string
	OriginalURL            string
	Path                   string
	BodyModel              string
	EndpointFamilyOverride string
}

// requestModel mirrors requestModel(req): the Gemini path model wins over
// the parsed body model. The caller trims where the Node call sites do.
func (v RequestView) requestModel() string {
	if model := requestModelFromGeminiPath(v.OriginalURL, v.Path); model != "" {
		return model
	}
	return v.BodyModel
}

// requestEndpointPath mirrors `(req.originalUrl || req.path || ”).split('?', 1)[0]`.
func (v RequestView) requestEndpointPath() string {
	source := v.OriginalURL
	if source == "" {
		source = v.Path
	}
	if index := strings.Index(source, "?"); index >= 0 {
		return source[:index]
	}
	return source
}

// geminiModelPathPattern mirrors requestModelFromGeminiPath's regex
// (case-insensitive, anchored at the query-free path end).
var geminiModelPathPattern = regexp.MustCompile(`(?i)/models/([^/:?#]+):(?:generateContent|streamGenerateContent|countTokens|embedContent)$`)

// requestModelFromGeminiPath mirrors requestModelFromGeminiPath.
func requestModelFromGeminiPath(originalURL, path string) string {
	source := originalURL
	if index := strings.Index(source, "?"); index >= 0 {
		source = source[:index]
	}
	if source == "" {
		source = path
	}
	match := geminiModelPathPattern.FindStringSubmatch(source)
	if len(match) < 2 || match[1] == "" {
		return ""
	}
	if decoded, err := url.PathUnescape(match[1]); err == nil {
		return decoded
	}
	return match[1]
}

// RequestEndpointFamily mirrors gatewayRequestEndpointFamily: the explicit
// override wins, otherwise the shared path vocabulary decides. It is the
// single family derivation for every layer (routing filter, declaration
// visibility, candidate window): duplicating the path vocabulary elsewhere
// re-introduces divergence between mapping source families and the candidate
// SQL parameter.
func (v RequestView) RequestEndpointFamily() string {
	if v.EndpointFamilyOverride != "" {
		return v.EndpointFamilyOverride
	}
	return EndpointFamilyFromPath(v.Method, v.requestEndpointPath())
}

// EndpointFamilyFromPath is the canonical request endpoint-family vocabulary
// (gatewayRequestEndpointFamily): OpenAI path families first, then the
// Anthropic messages family (POST only), then the Gemini families (POST only,
// bare /models excluded). Media mapping families (video_generation / tts) are
// not path families of this vocabulary: callers apply their explicit override
// before calling (routingRequestView / gw 媒体映射族).
func EndpointFamilyFromPath(method, pathAndQuery string) string {
	endpoint := pathAndQuery
	if index := strings.Index(endpoint, "?"); index >= 0 {
		endpoint = endpoint[:index]
	}
	if family := openAIRequestEndpointFamily(endpoint); family != "" {
		return family
	}
	if family := anthropicMessagesRequestEndpointFamily(method, endpoint); family != "" {
		return family
	}
	return geminiRequestEndpointFamily(method, endpoint)
}

// openAIRequestEndpointFamily mirrors openAIEndpointFamilyFromPath +
// openAIRequestEndpointFamily.
func openAIRequestEndpointFamily(endpoint string) string {
	path := strings.ToLower(trimSpace(endpoint))
	if path == "" {
		return ""
	}
	if strings.Contains(path, "/chat/completions") {
		return EndpointFamilyChatCompletions
	}
	if strings.Contains(path, "/responses") {
		return EndpointFamilyResponses
	}
	// 五域独立域族（自定义模型与模型映射设计 §6.2）：图片/向量/重排的请求
	// 族必须与 gatewaypreauth.gatewayRequestEndpointFamily 同词表，否则路由
	// 模型过滤与 404/503 声明判定会把同族映射源当成另一族（或空族），
	// 造成映射模型 404/漏选与跨域映射误命中。
	normalized := path
	if !strings.HasPrefix(normalized, "/") {
		normalized = "/" + normalized
	}
	normalized = replaceV1Prefix(normalized)
	switch {
	case normalized == "/images" || strings.HasPrefix(normalized, "/images/"):
		return EndpointFamilyImages
	case normalized == "/embeddings":
		return EndpointFamilyEmbeddings
	case normalized == "/rerank":
		return EndpointFamilyRerank
	}
	return ""
}

// anthropicMessagesRequestEndpointFamily mirrors
// anthropicMessagesRequestEndpointFamily.
func anthropicMessagesRequestEndpointFamily(method, endpoint string) string {
	if strings.ToUpper(method) != "POST" {
		return ""
	}
	normalizedPath := endpoint
	if !strings.HasPrefix(normalizedPath, "/") {
		normalizedPath = "/" + normalizedPath
	}
	normalizedPath = replaceV1Prefix(normalizedPath)
	if normalizedPath == "" {
		normalizedPath = "/"
	}
	if normalizedPath == "/messages" {
		return EndpointFamilyMessages
	}
	return ""
}

// geminiRequestEndpointFamily mirrors geminiRequestEndpointFamily: the
// plain '/models' family is rejected, every other Gemini family passes.
func geminiRequestEndpointFamily(method, endpoint string) string {
	if strings.ToUpper(method) != "POST" {
		return ""
	}
	family := geminiEndpointFamilyFromPath(endpoint)
	if family == EndpointFamilyGeminiModelsPath {
		return ""
	}
	return family
}

// replaceV1Prefix mirrors .replace(/^\/v1(?=\/|$)/, ”).
func replaceV1Prefix(path string) string {
	if strings.HasPrefix(path, "/v1") {
		rest := path[3:]
		if rest == "" || rest[0] == '/' {
			return rest
		}
	}
	return path
}

var (
	geminiInteractionsPattern = regexp.MustCompile(`^/interactions(?:/[^/]+(?:/cancel)?)?$`)
	geminiModelActionPattern  = regexp.MustCompile(`^/models/[^/]+:(generatecontent|streamgeneratecontent|counttokens|embedcontent)$`)
)

// geminiEndpointFamilyFromPath mirrors geminiEndpointFamilyFromPath
// (domain/gemini-endpoint-modes.ts).
func geminiEndpointFamilyFromPath(value string) string {
	path := strings.ToLower(trimSpace(value))
	if path == "" {
		return ""
	}
	normalizedPath := normalizedGeminiPath(path)
	if normalizedPath == "/models" {
		return EndpointFamilyGeminiModelsPath
	}
	if geminiInteractionsPattern.MatchString(normalizedPath) {
		return EndpointFamilyInteractions
	}
	match := geminiModelActionPattern.FindStringSubmatch(normalizedPath)
	if match == nil {
		return ""
	}
	switch match[1] {
	case "generatecontent":
		return EndpointFamilyGenerateContent
	case "streamgeneratecontent":
		return EndpointFamilyStreamGenerate
	case "counttokens":
		return EndpointFamilyCountTokens
	case "embedcontent":
		return EndpointFamilyEmbedContent
	}
	return ""
}

// normalizedGeminiPath mirrors normalizedGeminiPath.
func normalizedGeminiPath(pathAndQuery string) string {
	path := pathAndQuery
	if index := strings.Index(pathAndQuery, "?"); index >= 0 {
		path = pathAndQuery[:index]
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	normalized := replaceV1BetaPrefix(path)
	if normalized == "" {
		return "/"
	}
	return normalized
}

// replaceV1BetaPrefix mirrors .replace(/^\/v1beta(?=\/|$)/, ”).
func replaceV1BetaPrefix(path string) string {
	if strings.HasPrefix(path, "/v1beta") {
		rest := path[len("/v1beta"):]
		if rest == "" || rest[0] == '/' {
			return rest
		}
	}
	return path
}

// trimSpace is the shared strings.TrimSpace alias for call sites mirroring
// JS String#trim.
func trimSpace(value string) string {
	return strings.TrimSpace(value)
}
