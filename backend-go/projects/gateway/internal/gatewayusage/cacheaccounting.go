package gatewayusage

import "strings"

// CacheAccounting describes whether an upstream usage's input token count
// already includes cache-read / cache-write tokens. It is the single semantic
// switch behind cache-rate denominators:
//
//   - OpenAI 系与 Gemini 的输入总量已包含缓存命中/写入，缓存率 = read / input。
//   - Anthropic 原生 Messages 的 input_tokens 不包含缓存读写，缓存率 =
//     read / (input + read + write)（缓存率设计 §3 与 Anthropic 接入 §用量口径）。
//
// 计费仍按 usagepricing/billing 的 vendor 策略执行，本类型只服务调度与展示
// 口径，不改变账务。
type CacheAccounting uint8

const (
	// CacheAccountingInputIncludesCache：input_tokens 已包含缓存 token。
	CacheAccountingInputIncludesCache CacheAccounting = iota
	// CacheAccountingInputExcludesCache：input_tokens 不含缓存 token，分母需
	// 加上 cache_read_tokens 与 cache_write_tokens。
	CacheAccountingInputExcludesCache
)

// CacheAccountingForProtocolCode maps the gateway protocol code
// ('openai' / 'anthropic' / 'gemini') to its upstream usage semantics。
// 未知或空协议按 OpenAI 系处理（输入已含缓存），与既有默认一致。
func CacheAccountingForProtocolCode(protocolCode string) CacheAccounting {
	if strings.EqualFold(strings.TrimSpace(protocolCode), "anthropic") {
		return CacheAccountingInputExcludesCache
	}
	return CacheAccountingInputIncludesCache
}

// EffectiveInputTokens returns the cache-rate denominator for one window.
// 已含缓存的输入直接用 input；不含缓存的 Anthropic 原生口径为
// input + read + write，与设计文档的 cacheReadRateDenominator 对齐。
func (a CacheAccounting) EffectiveInputTokens(inputTokens, cacheReadTokens, cacheWriteTokens int64) int64 {
	if a == CacheAccountingInputExcludesCache {
		return inputTokens + cacheReadTokens + cacheWriteTokens
	}
	return inputTokens
}
