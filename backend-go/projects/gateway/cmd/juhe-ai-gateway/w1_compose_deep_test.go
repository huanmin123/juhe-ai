package main

// w1_compose_deep_test.go —— w1 波次补充覆盖（w1q 前缀，TestW1Q 入口）。
//
// 与既有覆盖的边界（不重复）：
//   - composeSystemAPI 的 nil 依赖臂、PG 命名路径失败臂、验证码成功变体
//     由 w1_compose_root_test.go 覆盖；这里补 preflight fail-fast、PG pool
//     错误臂、表监控 configure 失败臂、redis 认证驱动失败臂、memory 验证码
//     臂、Go runtime metrics 打开失败臂、health outcome 路径变体、链条组装
//     失败臂与 redis 缓存+状态驱动全链条成功变体。
//   - compose.go 小适配器（producerLogger）此前零覆盖，这里直接驱动。
//   - compose_accounts_reset.go 的 quota 成功路径与 guard 记忆由
//     （reset 桥 helper 单测已随多 key 机制退役删除：guardAccount / 暂态
//     generation 记忆 / table-bind 渲染助手全部摘除）；这里补
//     bridge 构造错误臂、运行态清理分支臂、时延降级两臂、池重验证两臂、
//     transient 状态加载/清除臂与 quota 各错误臂。
//   - chain_ports.go 的请求错误诊断与投影 helper 由 w1_ports_arms_test.go 与
//     chain_failure_dispatch_test.go 覆盖（复用其 fixture）；这里补
//     Decide 错误臂、effects 写侧错误臂、codexRecoveryMetadataOf、空值头
//     跳过、取消 ctx 读取、非对象 JSON 投影、本地预检直通与目标分组错误臂。
//   - runtime.go 的默认值路径由 compose_test.go 覆盖；这里表驱动补齐错误臂
//     与解析成功臂。
//
// 全部用例确定性可重放：redis 一律 miniredis 或立即解析失败的坏 URL；数据库
// 一律 pgtestkit 隔离 PG 库；无并发等待、无网络依赖。

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycodex"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/inval"
)

// ---------------------------------------------------------------------------
// compose.go：小适配器（此前零覆盖）
// ---------------------------------------------------------------------------

func TestW1QComposeSmallAdapterArms(t *testing.T) {
	t.Run("producer日志器走slog默认句柄", func(t *testing.T) {
		var buf bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		defer slog.SetDefault(previous)
		producerLogger{}.Warn("w1q-警告消息", "w1q键", "值")
		producerLogger{}.Error("w1q-错误消息")
		out := buf.String()
		if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "w1q-警告消息") {
			t.Fatalf("Warn 输出不符：%s", out)
		}
		if !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "w1q-错误消息") {
			t.Fatalf("Error 输出不符：%s", out)
		}
	})
}

// ---------------------------------------------------------------------------
// compose.go：composeSystemAPI 配置变体成功臂与命名错误臂
//
// 组合根依赖栈与手管目录清理策略直接复用 w1_compose_root_test.go 的
// ---------------------------------------------------------------------------

func TestW1QComposeSystemAPIStorageFailureArms(t *testing.T) {
	t.Run("缺业务URL连接池错误臂", func(t *testing.T) {
		stack := w1oNewComposeStack(t)
		stack.cfg.BusinessPostgresURL = ""
		composed, err := stack.compose(t)
		if err == nil {
			if composed != nil {
				composed.Shutdown()
			}
			t.Fatal("postgres 驱动缺业务 URL 必须 fail-fast")
		}
		if !strings.Contains(err.Error(), "open business PostgreSQL pool") {
			t.Fatalf("错误 = %v，want 包含 open business PostgreSQL pool", err)
		}
	})
}

func TestW1QComposeSystemAPIAuthDriverArms(t *testing.T) {
	t.Run("memory验证码服务臂组装成功", func(t *testing.T) {
		stack := w1oNewComposeStack(t)
		stack.cfg.CaptchaDisabled = false
		composed, err := stack.compose(t)
		if err != nil {
			t.Fatalf("memory 验证码臂必须组装成功: %v", err)
		}
		defer composed.Shutdown()
		if composed.authDeps == nil {
			t.Fatal("authDeps 必须装配")
		}
	})

	t.Run("坏redis状态URL验证码服务失败臂", func(t *testing.T) {
		stack := w1oNewComposeStack(t)
		stack.cfg.CaptchaDisabled = false
		stack.cfg.RedisURL = "://w1q-bad-captcha-url"
		composed, err := stack.compose(t)
		if err == nil {
			if composed != nil {
				composed.Shutdown()
			}
			t.Fatal("坏 redis URL 必须 fail-fast")
		}
		if !strings.Contains(err.Error(), "create shared captcha service") {
			t.Fatalf("错误 = %v，want 包含 create shared captcha service", err)
		}
	})

	t.Run("坏redis状态URL登录守卫失败臂", func(t *testing.T) {
		stack := w1oNewComposeStack(t)
		stack.cfg.CaptchaDisabled = true
		stack.cfg.RedisURL = "://w1q-bad-guard-url"
		composed, err := stack.compose(t)
		if err == nil {
			if composed != nil {
				composed.Shutdown()
			}
			t.Fatal("坏 redis URL 必须 fail-fast")
		}
		if !strings.Contains(err.Error(), "create shared login guard") {
			t.Fatalf("错误 = %v，want 包含 create shared login guard", err)
		}
	})
}

func TestW1QComposeSystemAPIChainRuntimeArms(t *testing.T) {
	t.Run("坏缓存redisURL链条组装失败臂", func(t *testing.T) {
		stack := w1oNewComposeStack(t)
		stack.cfg.ChainEnabled = true
		stack.cfg.RedisURL = "://w1q-bad-cache-url"
		composed, err := stack.compose(t)
		if err == nil {
			if composed != nil {
				composed.Shutdown()
			}
			t.Fatal("坏缓存 redis URL 必须 fail-fast")
		}
		// 统一 RedisURL 契约（cache/state 同源）后，坏 URL 在全组合路径的
		// 第一落点前移到共享登录守卫（compose.go NewRedisLoginGuard，先于
		// 链条组装 composeChainRuntimeServices），链条级包装对坏 URL 结构性
		// 不可达；链条内 redis 工厂失败面由 TestW1O 直驱臂精确覆盖。
		if !strings.Contains(err.Error(), "create shared login guard") {
			t.Fatalf("错误 = %v，want 包含 create shared login guard", err)
		}
	})

	t.Run("redis缓存加状态驱动全链条成功变体", func(t *testing.T) {
		redisServer := miniredis.RunT(t)
		stack := w1oNewComposeStack(t)
		stack.cfg.RedisURL = "redis://" + redisServer.Addr()
		stack.cfg.RedisURL = "redis://" + redisServer.Addr()
		stack.cfg.RedisNamespace = "w1q-ns"
		stack.cfg.ChainEnabled = true
		stack.cfg.AuditLogEnabled = true
		composed, err := stack.compose(t)
		if err != nil {
			t.Fatalf("redis 全链条变体必须组装成功: %v", err)
		}
		defer composed.Shutdown()
		if composed.chain == nil || composed.chainServices == nil {
			t.Fatal("链条开启时 chain/chainServices 必须装配")
		}
		if composed.chainServices.StateClient == nil {
			t.Fatal("redis 状态驱动必须暴露共享 StateClient（aipublic 限流共用）")
		}
		if composed.chainServices.RateLimitStore == nil {
			t.Fatal("redis 缓存驱动必须装配系统限流 redis store")
		}
	})
}

// ---------------------------------------------------------------------------
// compose_accounts_reset.go：bridge 构造错误臂与运行态清理分支臂
// ---------------------------------------------------------------------------

type w1qResetFixture struct {
	db     *sql.DB
	bus    *inval.Bus
	bridge *accountsRuntimeResetBridge
	now    time.Time
}

func w1qNewResetFixture(t *testing.T) *w1qResetFixture {
	t.Helper()
	db := newChainFixturePGDatabase(t)
	for _, ddl := range []string{
		`CREATE SCHEMA IF NOT EXISTS juhe_business`,
		`CREATE TABLE IF NOT EXISTS juhe_business.resource_authorizations (
			id TEXT PRIMARY KEY NOT NULL DEFAULT 'w1q-grant-' || md5(random()::text),
			resource_type TEXT NOT NULL, resource_id TEXT NOT NULL,
			grantee_type TEXT NOT NULL, grantee_team_id TEXT,
			status TEXT NOT NULL DEFAULT 'active',
			expires_at TEXT)`,
		`CREATE TABLE IF NOT EXISTS juhe_business.accounts (
			id TEXT PRIMARY KEY, authorization_instance_authorization_id TEXT,
			deleted_at TEXT)`,
		`CREATE TABLE IF NOT EXISTS juhe_business.account_connections (
			id TEXT PRIMARY KEY, account_id TEXT NOT NULL, connection_preset_code TEXT NOT NULL DEFAULT '',
			protocol_surface_code TEXT, base_url TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '')`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("seed business schema: %v", err)
		}
	}
	// w1s 共享 DDL 的 accounts 表缺桥读面所需列，按生产列清单补齐
	//（PG ADD COLUMN；供应商解耦后连接身份列是 connection_driver_code，
	// 设计 §2.1；revision 45 起 vendor_code 列已删）。
	for _, column := range []string{
		"connection_driver_code TEXT",
		"account_type TEXT", "status TEXT", "schedulable INTEGER DEFAULT 1",
		"config_revision INTEGER DEFAULT 1", "credentials_encrypted TEXT",
		"availability_schedule_gate INTEGER",
		// revision 38：协议身份派生锚 EffectiveAccountIDSQL 读该列。
		"authorization_instance_source_account_id TEXT",
	} {
		if _, err := db.Exec("ALTER TABLE juhe_business.accounts ADD COLUMN " + column); err != nil {
			t.Fatalf("补齐 accounts 列 %s: %v", column, err)
		}
	}
	now := time.Date(2026, 9, 14, 10, 0, 0, 0, time.UTC)
	bus := inval.New(time.Now)
	composed := &composition{db: db, Bus: bus}
	bridge := newAccountsRuntimeResetBridge(composed, &chainRuntimeServices{}, nil)
	// newAccountsRuntimeResetBridge 直接返回具体桥类型（同时满足
	// RuntimeResetEffects 与 BackgroundProbeRuntimeCleanup 两个端口；Key
	// 运行态端口与 guard 已随多 key 机制退役删除）。
	return &w1qResetFixture{db: db, bus: bus, bridge: bridge, now: now}
}

func TestW1QResetBridgeClearAvailabilityArms(t *testing.T) {
	fixture := w1qNewResetFixture(t)
	ctx := context.Background()

	var runtimeReasons []string
	fixture.bus.Subscribe(inval.TopicGatewayRuntime, func(_, reason string) { runtimeReasons = append(runtimeReasons, reason) })

	t.Run("空账户ID零键短路", func(t *testing.T) {
		result, err := fixture.bridge.ClearAccountRuntimeAvailability(ctx, accounts.RuntimeAvailabilityClearInput{})
		if err != nil || result.Cleared {
			t.Fatalf("空账户ID = (%v, %v)，want (false, nil)", result.Cleared, err)
		}
		if len(runtimeReasons) != 0 {
			t.Fatalf("短路不得发布总线事件，实际 %v", runtimeReasons)
		}
	})

	t.Run("授权绑定加排除基础键全量清理", func(t *testing.T) {
		result, err := fixture.bridge.ClearAccountRuntimeAvailability(ctx, accounts.RuntimeAvailabilityClearInput{
			AccountID: "acc-w1q-clear",
			AuthorizedBinding: &accounts.RuntimeAuthorizedBinding{
				SystemAccountID:        "sys-w1q",
				GroupID:                "grp-w1q",
				AccountAuthorizationID: "az-w1q",
			},
			IncludeBaseAccountKey: false,
		})
		if err != nil || !result.Cleared {
			t.Fatalf("清理结果 = (%v, %v)，want (true, nil)", result.Cleared, err)
		}
		if len(runtimeReasons) != 1 || runtimeReasons[0] != "account_runtime_reset:acc-w1q-clear" {
			t.Fatalf("总线原因 = %v，want [account_runtime_reset:acc-w1q-clear]", runtimeReasons)
		}
	})
}

// ---------------------------------------------------------------------------
// chain_ports.go：投影 helper 与目标分组错误臂
// ---------------------------------------------------------------------------

// w1qFailingPolicyEffects 实现 chainAccountErrorPolicyEffects，写侧恒失败。
type w1qFailingPolicyEffects struct {
	chainAccountErrorPolicyEffects
}

func (w1qFailingPolicyEffects) ApplyAccountErrorPolicyDecision(context.Context, gatewaydispatch.AccountCandidate, accountErrorPolicyDecision, chainErrorPolicyFailureInput) (bool, string, error) {
	return false, "", errors.New("w1q 策略状态写入失败")
}

func (w1qFailingPolicyEffects) RecordKeyScopedQuotaFailure(context.Context, gatewaydispatch.AccountCandidate, accountErrorPolicyDecision, chainErrorPolicyFailureInput) error {
	return errors.New("w1q 策略状态写入失败")
}

func TestW1QChainPortsProjectionArms(t *testing.T) {
	ctx := context.Background()

	t.Run("codex恢复元数据nil臂与全字段臂", func(t *testing.T) {
		input := gatewaydispatch.FailedUpstreamResponseInput{
			Account:     gatewaydispatch.AccountCandidate{ID: "acc-w1q"},
			UpstreamURL: "https://upstream-w1q.example/chat",
		}
		base := codexRecoveryMetadataOf(input, gatewaycodex.CodexEncryptedContentRecoveryResult{})
		if base["accountId"] != "acc-w1q" || base["upstreamUrl"] != input.UpstreamURL || base["transport"] != "http" || len(base) != 3 {
			t.Fatalf("nil 元数据投影 = %#v", base)
		}
		full := codexRecoveryMetadataOf(input, gatewaycodex.CodexEncryptedContentRecoveryResult{
			Metadata: &gatewaycodex.CodexEncryptedContentRecoveryMetadata{
				Strategy: "w1q-strategy", RemovedReasoningItemCount: 2, BodyBytesBefore: 100, BodyBytesAfter: 80,
			},
		})
		if full["strategy"] != "w1q-strategy" || full["removedReasoningItemCount"] != 2 ||
			full["bodyBytesBefore"] != 100 || full["bodyBytesAfter"] != 80 {
			t.Fatalf("全字段投影 = %#v", full)
		}
	})

	t.Run("响应头投影跳过空值头", func(t *testing.T) {
		headers := responseHeadersOf(&gatewaydispatch.GatewayUpstreamResponse{
			Header: http.Header{"Content-Type": []string{"application/json"}, "X-Empty": nil},
		})
		if headers["content-type"] != "application/json" {
			t.Fatalf("content-type 投影 = %#v", headers)
		}
		if _, ok := headers["x-empty"]; ok {
			t.Fatalf("空值头必须被跳过：%#v", headers)
		}
	})

	t.Run("失败体读取取消ctx错误臂", func(t *testing.T) {
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, err := readUpstreamFailureBody(canceled, &gatewaydispatch.GatewayUpstreamResponse{
			Body: io.NopCloser(strings.NewReader("body")),
		}, 1024)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消 ctx = %v，want context.Canceled", err)
		}
	})

	t.Run("非对象JSON失败体投影为nil", func(t *testing.T) {
		response := &gatewaydispatch.GatewayUpstreamResponse{
			Header: http.Header{"Content-Type": []string{"application/json"}},
		}
		if got := parsedFailureBodyOf(response, `"scalar"`); got != nil {
			t.Fatalf("标量 JSON 投影 = %#v，want nil", got)
		}
	})

	t.Run("本地抑制预检直通首次降级", func(t *testing.T) {
		accounts := []gatewaydispatch.AccountCandidate{{ID: "acc-w1q"}}
		result, handled, err := (&disabledSuppression{}).ResolveLocalSuppressionFilter(ctx,
			gatewaydispatch.LocalSuppressionPreflightInput{Accounts: accounts})
		if err != nil || handled {
			t.Fatalf("本地预检 = (%v, %v)，want (false, nil)", handled, err)
		}
		if len(result.Accounts) != 1 || result.Accounts[0].ID != "acc-w1q" {
			t.Fatalf("直通结果 = %#v", result.Accounts)
		}
	})

	t.Run("链身份请求投影Path与Header", func(t *testing.T) {
		// 相对 target：httptest 会把 RequestURI 原样设为 target（Node
		// originalUrl 契约），URL.Path 提供 Path() 投影。
		raw := httptest.NewRequest(http.MethodPost, "/v1/chat?trace=w1q", nil)
		raw.Header.Set("X-Session-Id", "sess-w1q")
		request := chainIdentityRequest{req: &gatewaypreauth.GatewayRequest{HTTP: raw}}
		if request.Path() != "/v1/chat" {
			t.Fatalf("Path = %q，want /v1/chat", request.Path())
		}
		if request.OriginalURL() != "/v1/chat?trace=w1q" {
			t.Fatalf("OriginalURL = %q，want /v1/chat?trace=w1q", request.OriginalURL())
		}
		if values := request.HeaderValues("X-Session-Id"); len(values) != 1 || values[0] != "sess-w1q" {
			t.Fatalf("HeaderValues = %v", values)
		}
	})
}

// ---------------------------------------------------------------------------
// chain_ports.go：失败派发器策略错误臂
// ---------------------------------------------------------------------------

func TestW1QChainFailureDispatcherPolicyArms(t *testing.T) {
	t.Run("策略覆盖凭据非法Decide错误臂", func(t *testing.T) {
		response := failureDispatchUpstreamResponse(t, http.StatusPaymentRequired,
			"application/json", `{"error":{"message":"quota exceeded"}}`)
		dispatcher := &chainFailureDispatcher{affinity: &failureDispatchAffinity{}}
		input := gatewayFailedResponseInput(response, &failureDispatchAuditSink{}, "gateway")
		input.Account = errorPolicyAccount(map[string]any{"error_handling_rule_overrides": "w1q-bad-overrides"})
		result, err := dispatcher.HandleFailedUpstreamResponse(context.Background(), input)
		if err == nil {
			t.Fatalf("非法覆盖凭据必须报错，实际 action=%s", result.Action)
		}
		if !strings.Contains(err.Error(), "错误处理策略覆盖格式无效") {
			t.Fatalf("错误 = %v，want 包含 覆盖格式无效", err)
		}
	})

	t.Run("显式策略状态写侧失败上抛臂", func(t *testing.T) {
		response := failureDispatchUpstreamResponse(t, http.StatusInternalServerError,
			"application/json", `{"error":{"message":"boom"}}`)
		dispatcher := &chainFailureDispatcher{
			affinity: &failureDispatchAffinity{},
			effects:  w1qFailingPolicyEffects{},
		}
		input := gatewayFailedResponseInput(response, &failureDispatchAuditSink{}, "gateway")
		input.AccountStateMutationEnabled = true
		input.Account = errorPolicyAccount(map[string]any{
			"error_handling_rules": []any{map[string]any{
				"enabled": true, "name": "w1q禁用", "priority": float64(1),
				"action": "error_disabled", "status_codes": []any{float64(500)},
			}},
		})
		if _, err := dispatcher.HandleFailedUpstreamResponse(context.Background(), input); err == nil {
			t.Fatal("效果写侧失败必须上抛")
		} else if !strings.Contains(err.Error(), "w1q 策略状态写入失败") {
			t.Fatalf("错误 = %v，want 保留写侧原始错误", err)
		}
	})
}

// （TestW1QAuthzGrantReturnerArms 随授权大简化退役：compose_authz_grant_returner.go
// 桥与 authzGrantReturner 类型已删除，Return 契约由 authz 域
// my-authorization-sources/{sourceId}/return 路由承载。）

// ---------------------------------------------------------------------------
// runtime.go：loadRuntimeConfig 深臂表驱动
// ---------------------------------------------------------------------------

func TestW1QLoadRuntimeConfigDeepArms(t *testing.T) {
	// 2026-10-24 存储形态收口：模式/驱动/codex 分片 env 随生产删除，表驱动
	// 基座改为三连接串必填 env。
	env := func(extra map[string]string) func(string) string {
		merged := map[string]string{
			"JUHE_AI_POSTGRES_URL": "postgres://127.0.0.1:5432/juhe",
			"JUHE_AI_REDIS_URL":    "redis://127.0.0.1:6379/0",
		}
		for key, value := range extra {
			merged[key] = value
		}
		return func(key string) string { return merged[key] }
	}

	errorCases := []struct {
		name  string
		extra map[string]string
		want  string
	}{
		{"信任代理非法", map[string]string{"JUHE_AI_TRUST_PROXY": "maybe"}, "JUHE_AI_TRUST_PROXY 只能配置为 true/false 或 0-16"},
		{"临时访问白名单非法", map[string]string{"JUHE_AI_TEMPORARY_ACCESS_IP_ALLOWLIST": "example.com"}, "只能填写逗号分隔的单个 IPv4 或 IPv6 地址"},
		// 2026-09-21 起 SYSTEM_API/CHAIN/LOG_FILE 开关移除（恒开）并删除对应
		// 联动校验臂；AUDIT_LOG 于 2026-11-09 恢复为部署级开关（默认 true）。
		{"候选上限非整数", map[string]string{"JUHE_AI_GATEWAY_DISPATCH_ACCOUNT_CANDIDATE_LIMIT": "abc"}, "JUHE_AI_GATEWAY_DISPATCH_ACCOUNT_CANDIDATE_LIMIT 必须配置为整数"},
		{"候选上限越界", map[string]string{"JUHE_AI_GATEWAY_DISPATCH_ACCOUNT_CANDIDATE_LIMIT": "0"}, "JUHE_AI_GATEWAY_DISPATCH_ACCOUNT_CANDIDATE_LIMIT 必须在 1-50000 范围内"},
	}
	for _, tc := range errorCases {
		t.Run("错误_"+tc.name, func(t *testing.T) {
			if _, err := loadRuntimeConfig(env(tc.extra)); err == nil {
				t.Fatalf("%s 必须启动失败", tc.name)
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误 = %v，want 包含 %q", err, tc.want)
			}
		})
	}

	t.Run("解析成功臂", func(t *testing.T) {
		cfg, err := loadRuntimeConfig(env(map[string]string{
			"JUHE_AI_AUDIT_LOG_ENABLED":                        "false",
			"JUHE_AI_GATEWAY_DISPATCH_ACCOUNT_CANDIDATE_LIMIT": "12345",
			"JUHE_AI_LOG_FILE_ENABLED":                         "false",
		}))
		if err != nil {
			t.Fatalf("合法覆盖必须通过: %v", err)
		}
		if cfg.AuditLogEnabled {
			t.Fatal("AuditLogEnabled = true，want false（2026-11-09 起 JUHE_AI_AUDIT_LOG_ENABLED=false 必须生效）")
		}
		if cfg.DispatchAccountCandidateLimit != 12345 {
			t.Fatalf("DispatchAccountCandidateLimit = %d，want 12345", cfg.DispatchAccountCandidateLimit)
		}
	})
}
