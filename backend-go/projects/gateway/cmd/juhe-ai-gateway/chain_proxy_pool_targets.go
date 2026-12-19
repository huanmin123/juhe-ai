package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-platform/proxyresolve"
)

// chainProxyPoolTargetResolver is the dispatch-preparation adapter over the
// shared resolver with a gateway lease writer (proxy design §10.1). It only
// acts on pool-bound candidates; unbound candidates pass through unchanged.
type chainProxyPoolTargetResolver struct {
	resolver chainProxyTargetResolver
	logger   *slog.Logger
}

func newChainProxyPoolTargetResolver(resolver chainProxyTargetResolver, logger *slog.Logger) *chainProxyPoolTargetResolver {
	if resolver == nil {
		return nil
	}
	return &chainProxyPoolTargetResolver{resolver: resolver, logger: logger}
}

func (r *chainProxyPoolTargetResolver) ResolveAccountProxyTarget(
	ctx context.Context,
	account gatewaydispatch.AccountCandidate,
) (gatewaydispatch.AccountCandidate, error) {
	if r == nil || r.resolver == nil || account.ProxyPoolID == nil ||
		strings.TrimSpace(*account.ProxyPoolID) == "" {
		return account, nil
	}
	if account.ProxyMemberAssignable && account.ProxyURL != nil && strings.TrimSpace(*account.ProxyURL) != "" {
		return account, nil
	}
	targets, err := r.resolver.ResolveBatch(ctx, []string{account.ID})
	if err != nil {
		// A store failure is fail-closed for pool accounts: never fall back to
		// a direct dial or a stale member URL (proxy design §7.4).
		r.warn("池代理目标解析失败", account, "resolve_error", err)
		return chainProxyPoolUnavailableAccount(account, "代理池当前不可用，将在下一次请求重新分配"), nil
	}
	target, ok := targets[account.ID]
	if !ok || !target.Available() || target.Kind == proxyresolve.KindDirect || strings.TrimSpace(target.URL) == "" {
		message := strings.TrimSpace(target.UnavailableMessage)
		if message == "" {
			message = "代理池当前不可用，将在下一次请求重新分配"
		}
		r.warn("池代理目标不可用", account, "pool_reason", target.UnavailableCode, "message", message)
		return chainProxyPoolUnavailableAccount(account, message), nil
	}
	poolID := target.PoolID
	if poolID == "" {
		poolID = strings.TrimSpace(*account.ProxyPoolID)
	}
	profileID := target.ProfileID
	memberID := target.MemberProfileID
	if memberID == "" {
		memberID = profileID
	}
	account = chainApplyPoolTarget(account, poolID, profileID, memberID, target.URL)
	if target.Assigned && r.logger != nil {
		r.logger.Info("请求时修复代理池租约", "account_id", account.ID,
			"pool_id", poolID, "old_member", target.PreviousProfileID,
			"new_member", profileID, "assignment_reason", target.AssignmentReason,
			"generation", target.Generation)
	}
	return account, nil
}

func chainApplyPoolTarget(
	account gatewaydispatch.AccountCandidate,
	poolID, profileID, memberID, proxyURL string,
) gatewaydispatch.AccountCandidate {
	account.ProxyPoolID = &poolID
	account.ProxyProfileID = &profileID
	account.ProxyMemberProfileID = &memberID
	account.ProxyURL = &proxyURL
	account.ProxyMemberAssignable = true
	account.ProxyProfileUnavailable = nil
	account.ProxyProfileErrorMessage = nil
	return account
}

func chainProxyPoolUnavailableAccount(
	account gatewaydispatch.AccountCandidate,
	message string,
) gatewaydispatch.AccountCandidate {
	account.ProxyProfileID = nil
	account.ProxyMemberProfileID = nil
	account.ProxyURL = nil
	account.ProxyMemberAssignable = false
	unavailable := true
	account.ProxyProfileUnavailable = &unavailable
	account.ProxyProfileErrorMessage = &message
	return account
}

func (r *chainProxyPoolTargetResolver) warn(message string, account gatewaydispatch.AccountCandidate, extra ...any) {
	if r == nil || r.logger == nil {
		return
	}
	fields := []any{
		"account_id", account.ID,
		"pool_id", stringValueOf(account.ProxyPoolID),
		"pool_reason", proxyresolve.CodeProxyPoolUnavailable,
	}
	fields = append(fields, extra...)
	r.logger.Warn(message, fields...)
}

// chainProxyPasswordDecrypter reads the proxy_profiles.password_encrypted
// envelope with the same account secret used by the rest of the gateway.
type chainProxyPasswordDecrypter struct {
	secret string
}

func (d chainProxyPasswordDecrypter) DecryptProxyPassword(_ context.Context, encrypted string) (string, error) {
	var envelope struct {
		Password *string `json:"password"`
	}
	if err := accounts.DecryptJSON(d.secret, encrypted, &envelope); err != nil {
		return "", err
	}
	if envelope.Password == nil {
		return "", errors.New("代理密码缺失")
	}
	return *envelope.Password, nil
}
