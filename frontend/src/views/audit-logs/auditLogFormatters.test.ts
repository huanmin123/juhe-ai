import { describe, expect, it } from 'vitest'
import { sampleReasonText, sessionClientTypeText } from './auditLogFormatters'

describe('审计详情客户端类型文案', () => {
  it('覆盖后端客户端画像全集（gatewaycodex/strategy.go ClientProfile* 常量）', () => {
    expect(sessionClientTypeText('codex')).toBe('Codex')
    expect(sessionClientTypeText('claude_code')).toBe('Claude Code')
    expect(sessionClientTypeText('gemini_cli')).toBe('Gemini CLI')
    expect(sessionClientTypeText('generic_openai')).toBe('OpenAI 兼容客户端')
    expect(sessionClientTypeText('generic_anthropic')).toBe('Anthropic 兼容客户端')
    expect(sessionClientTypeText('generic_gemini')).toBe('Gemini 兼容客户端')
  })

  it('历史兼容值、空值与未知取值', () => {
    expect(sessionClientTypeText('claude-code')).toBe('Claude Code')
    expect(sessionClientTypeText(undefined)).toBe('未识别')
    expect(sessionClientTypeText('')).toBe('未识别')
    expect(sessionClientTypeText('brand_new_client')).toBe('未识别')
  })
})

describe('审计详情采样原因文案', () => {
  it('覆盖后端 sampleReasonForOutcome 封闭取值', () => {
    expect(sampleReasonText('full_capture')).toBe('问题链路（不按成功采样率筛选）')
    expect(sampleReasonText('success_hot_full_retention')).toBe('成功热窗口全量留存')
    expect(sampleReasonText('success_metadata_only')).toBe('成功仅保留元信息')
    expect(sampleReasonText('success_sample_0.1')).toBe('普通成功采样命中（采样率 0.1）')
    expect(sampleReasonText('gateway_metadata_only')).toBe('仅捕获元信息（网关请求）')
    expect(sampleReasonText('manual_account_test_metadata_only')).toBe('仅捕获元信息（AI账户测试）')
  })

  it('未登记取值带中文前缀，不裸展示内部码', () => {
    expect(sampleReasonText('brand_new_reason')).toBe('未知采样原因：brand_new_reason')
    expect(sampleReasonText(undefined)).toBe('-')
  })
})
