package accountbalance

// 余额执行入口。账户多 key 退役（2026-12-10）：原多 Key 执行核心
// （executeMultiKeyBalanceQuery 的共享 deadline + 有界并发逐 Key 查询、
// aggregateMultiKeyBalance 的 sum/shared 合计规则与 keyBalance 逐 Key 明细）
// 随 api_keys 凭据池整体退役；余额查询恒为账户唯一 api_key 的单 Key 直查，
// 行为与原单 Key 路径完全一致。

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ExecuteAccountBalanceQuery is the balance execution entry shared by the three
// writers（J2 周期/首探、jobs 自动探测、gateway 手动刷新）。BUG-0286：成功返回
// （含上游失败形态的 QueryResult）统一在此打点余额输入身份摘要——快照负载携带
// inputDigest，gateway 读端以账户当前列值现算同一摘要做显示匹配；本地错误
// （解封失败等）不产生快照，无需打点。摘要输入含凭据逻辑身份（base_url + 账户
// 唯一 api_key）、proxy_profile_id 与 proxy_pool_id + 有效租约成员档案 ID
// （代理池设计 §10.3：credential_fingerprint 只覆盖主 Key；池绑定账户的查询
// 出口是租约成员，租约迁移必须立即失效旧快照）。
func ExecuteAccountBalanceQuery(ctx context.Context, input Input, options QueryOptions) (QueryResult, error) {
	result, err := executeAccountBalanceQuery(ctx, input, options)
	if err == nil {
		// 身份计算重复解封一次凭据（AES-GCM 解密 + JSON 解析，微秒级），
		// 换取执行路径零侵入；解封失败时不打点（读端按缺摘要处理 = 不显示
		// 快照，安全方向）。
		if payload, _, perr := resolveCredentialPayload(input, options.Secret); perr == nil {
			result.Snapshot.InputDigest = BalanceInputDigest(input.Provider, input.CredentialFingerprint, input.ConfigJSON, CredentialBalanceIdentity(payload), input.ProxyProfileID, input.ProxyPoolID, input.ProxyMemberProfileID)
		}
	}
	return result, err
}

func executeAccountBalanceQuery(ctx context.Context, input Input, options QueryOptions) (QueryResult, error) {
	now := time.Now
	if options.Now != nil {
		now = options.Now
	}
	if err := input.Validate(now().UTC()); err != nil {
		return QueryResult{}, err
	}
	if strings.TrimSpace(options.Secret) == "" {
		return QueryResult{}, errors.New("account-balance direct HTTP 缺少 credential secret")
	}
	// 凭据收口后恒为账户唯一 api_key：原「>1 Key 走 executeMultiKeyBalanceQuery
	// 并发池合并」的分支删除，执行面与原单 Key 路径一致。
	return ExecuteBalanceQuery(ctx, input, options)
}

// resolveCredentialPayload unseals the input credential envelope (same
// selection order and error wrapping as ExecuteBalanceQuery) and returns the
// plaintext payload map plus the envelope Kind. 多 Key 退役后 Kind 只服务摘要
// 打点的解封复用。
func resolveCredentialPayload(input Input, secret string) (map[string]any, string, error) {
	credential := input.APIKey
	if strings.TrimSpace(credential.Ciphertext) == "" {
		credential = input.Credential
	}
	var payload map[string]any
	if err := openCredential(secret, credential, "api_key", &payload); err != nil {
		return nil, "", fmt.Errorf("account-balance API Key envelope 无法安全解封: %w", err)
	}
	return payload, credential.Kind, nil
}
