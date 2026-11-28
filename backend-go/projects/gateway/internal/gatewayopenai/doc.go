// Package gatewayopenai is the G02 slice of the W4-W5 gateway chain: the
// complete OpenAI v1 protocol driver.
//
// It mirrors backend/src/modules/gateway/protocols/openai-v1:
//
//   - request transformation (model mapping, upstream URL, request lane),
//   - SSE stream parsing and the incremental stream inspector,
//   - buffered (non-stream) response semantics and the SSE inspection
//     buffer,
//   - usage extraction and the stream usage fallback,
//   - upstream error payload normalization.
//
// All behavior is verified against shared/platform/mockupstream scenarios
// with zero real network egress.
package gatewayopenai

import (
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
)

// Protocol identity constants (mirrors domain/provider-protocol.ts).
const (
	ProtocolCode    = "openai"
	ProtocolVersion = "v1"

	// ResponseProtocol mirrors the driver responseProtocol value.
	ResponseProtocol = gatewayproto.ResponseProtocolOpenAI
	// ClientErrorProtocol mirrors clientErrorProtocol.
	ClientErrorProtocol = "openai"
	// DefaultClientProfile mirrors defaultClientProfile.
	DefaultClientProfile = "generic_openai"

	// Endpoint family tokens.
	FamilyChatCompletions       = "chat_completions"
	FamilyResponses             = "responses"
	FamilyAnthropicMessages     = "messages"
	FamilyGeminiGenerateContent = "generate_content"
	FamilyGeminiStreamGenerate  = "stream_generate_content"
	// M4b 媒体映射族（媒体设计 §9 hybrid 行）：与 schema 端点族 seed 同码；
	// 媒体映射是同族模型名改写（source 对外媒体模型名 → upstream 真实上游
	// 媒体模型名），执行走 OpenAI 形态媒体端点
	//（/v1/video/generations、/v1/audio/speech）。
	FamilyVideoGeneration = "video_generation"
	FamilyTts             = "tts"
	// 五域独立域同族改名族（自定义模型与模型映射设计 §6.2，2026-11-26 入 10
	// pair 矩阵）：上游面是 OpenAI 形态媒体端点（/v1/images、/v1/embeddings、
	// /v1/rerank），只做模型名改写，不做协议转换。
	FamilyImages     = "images"
	FamilyEmbeddings = "embeddings"
	FamilyRerank     = "rerank"
)
