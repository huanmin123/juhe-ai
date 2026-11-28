package manualtest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/proberepo"
	"github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
)

// 手动账号测试执行器：Node worker 侧 runAccountTestQueueItem 诊断链的 Go 收口。
//   - 任务认领由 accounttest.ManualTestQueue 完成（mark_running → 执行器 →
//     complete/fail/cancel + started_at 围栏）；
//   - draft 路径：任务行 draft_account_encrypted v1 信封解密（Node
//     accountTestDraftSnapshot；解密/规范化失败回退保存账户路径）；
//   - 保存账户路径：proberepo 视图解析（find_account_for_test +
//     find_openai_account_for_group 双查询投影）；
//   - 诊断执行：accountprobe.ManualDiagnostics（Key 池 / 单凭据分级，
//     [10s,20s,30s]，images_json 单次 120s）；
//   - 结果写回：result_json 信封对齐 Node AccountTestResult（诊断失败走
//     fail + 信封，配置错误走 fail 无信封，取消走 cancel）。
//
// 已知边界（与 Node worker 的差异，均不产生错误状态写入）：
//   - 不复刻 OAuth token 刷新（jobs 探针窄路径约定，凭据按快照原样使用）；
//     代理档案已支持：draft 快照带 proxyProfileId 时经 ProxyResolver 解析出
//     站 URL 并注入 View.ProxyURL（探针按其构造共享 client）；
//   - 保存账户路径不重放 gateway 的可用性文案门（任务创建时已门禁；创建到
//     执行之间的状态漂移窗口不再拦截）；
//   - stateTargetAccountId 仅用于定位表单草稿归属，执行一律使用快照凭据，
//     不回读状态账户行（Node 的授权实例二次门禁属创建时检查）。

// unsupportedGatewayProtocolTestMessage 对齐 Node worker 侧同名文案。
const unsupportedGatewayProtocolTestMessage = "当前仅支持测试 OpenAI、Anthropic 或 Gemini 协议账户"

// accountMissingMessage 对齐 Node worker 侧 loadAccountForTest 缺失文案。
const accountMissingMessage = "账户不存在"

// SavedAccountSource 是保存账户路径的视图解析 port（proberepo.Store 实现）。
type SavedAccountSource interface {
	LoadAccountForTest(ctx context.Context, accountID string) (*proberepo.AccountForTestView, error)
	LoadAccountForGroup(ctx context.Context, groupID, accountID, systemAccountID string) (*proberepo.CandidateAccount, error)
}

// ExecutorOptions 组装执行器。
type ExecutorOptions struct {
	// Probe 是诊断引擎（手动测试分支：池 / 单凭据分级）。
	Probe *accountprobe.Service
	// SavedAccounts 提供保存账户路径视图；nil 时保存账户路径任务按
	// “账户不存在”失败（draft 路径不受影响）。
	SavedAccounts SavedAccountSource
	// Secret 是凭据 v1 信封密钥（解密 draft_account_encrypted）。
	Secret string
	// Now 供总耗时测量；nil 使用 time.Now。
	Now func() time.Time
	// ProxyResolver 把草稿/任务绑定的代理档案解析为出站 URL；nil 时草稿
	// 路径保持直连（海外上游直连不可达，装配侧必须注入）。
	ProxyResolver func(ctx context.Context, proxyProfileID string) (string, error)
}

// Executor 实现 accounttest.ManualTestExecutor 语义（经 Adapter 注入队列）。
type Executor struct {
	probe         *accountprobe.Service
	savedAccounts SavedAccountSource
	secret        string
	now           func() time.Time
	proxyResolver func(ctx context.Context, proxyProfileID string) (string, error)
}

// NewExecutor 构建执行器；依赖缺失返回错误。
func NewExecutor(options ExecutorOptions) (*Executor, error) {
	if options.Probe == nil {
		return nil, errors.New("manualtest 缺少诊断探针服务")
	}
	if strings.TrimSpace(options.Secret) == "" {
		return nil, errors.New("manualtest 缺少凭据解密密钥")
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &Executor{probe: options.Probe, savedAccounts: options.SavedAccounts, secret: options.Secret, now: now, proxyResolver: options.ProxyResolver}, nil
}

// Execute 执行单条测试任务（队列在 mark_running 之后调用）。
func (e *Executor) Execute(ctx context.Context, task accounttest.ManualTestTaskRecord, report accounttest.ProgressReporter) (accounttest.ManualTestTaskExecutorResult, error) {
	startedAt := e.now()
	view, failMessage, err := e.resolveView(ctx, task)
	if err != nil {
		return accounttest.ManualTestTaskExecutorResult{}, err
	}
	if failMessage != "" {
		// Node：配置/定位错误走 failAccountTestTask（无结果信封）。
		return accounttest.ManualTestTaskExecutorResult{Success: false, Message: failMessage}, nil
	}
	// resolveView 的 nil 视图路径恒伴随 failMessage 或 err（draft 回退与保存
	// 账户缺失都以消息收口），原 `view == nil` 兜底不可达，w12h 授权后删除。
	limited := strings.EqualFold(strings.TrimSpace(task.Diagnostics), "limited")
	connectionTest := isConnectionTestTask(task)
	reportProgress(report, view, connectionTest)
	var observation *accountquality.ProbeObservation
	var poolAttempts []accountprobe.PoolKeyAttempt
	var diagErr error
	if connectionTest {
		// 连接测试任务（model / test_endpoint_mode 均为 NULL）：只验证凭证与
		// 上游可达性，不调用模型、不生成产物。
		observation, poolAttempts, diagErr = e.probe.ManualConnectivityDiagnostics(ctx, view, limited)
	} else {
		observation, poolAttempts, diagErr = e.probe.ManualDiagnostics(ctx, view, limited)
	}
	if diagErr != nil {
		// 连接测试在账户没有可用探测形态、草稿缺连接 preset 等配置错误上会
		// 返回非 nil error；这类错误必须落失败结果，不能误标为“已取消”。
		// 只有调用方上下文真正取消才走 cancel 语义。
		return manualTestDiagFailureResult(ctx, diagErr), nil
	}
	if ctx.Err() != nil {
		// Node：controller.signal.aborted → markAccountTestTaskCanceled。
		return accounttest.ManualTestTaskExecutorResult{Canceled: true}, nil
	}
	// ManualDiagnostics 的服务端契约：至少一个分级阶段，返回非 nil 观测或
	// 非 nil 错误，原 `observation == nil` 兜底不可达，w12h 授权后删除。
	result := e.buildResult(task, view, observation, poolAttempts, startedAt)
	return accounttest.ManualTestTaskExecutorResult{
		Success:    result.Success,
		Message:    result.Message,
		ResultJSON: result.envelopeJSON,
	}, nil
}

// manualTestDiagFailureResult 把诊断入口返回的错误归类为取消或配置/执行失败。
// 诊断服务只有在调用方上下文取消时才返回 ctx 错误；其余错误（无可用连接
// 测试形态、视图缺失等）都应以失败结果落库并保留原始文案。
func manualTestDiagFailureResult(ctx context.Context, err error) accounttest.ManualTestTaskExecutorResult {
	if ctx.Err() != nil {
		return accounttest.ManualTestTaskExecutorResult{Canceled: true}
	}
	return accounttest.ManualTestTaskExecutorResult{Success: false, Message: err.Error()}
}

// isConnectionTestTask 判定任务是否为连接测试：网关创建连接测试任务时
// model / test_endpoint_mode 均写 NULL，模型测试任务由 ManualTestSelection
// 解析出非空值，二者互斥。
func isConnectionTestTask(task accounttest.ManualTestTaskRecord) bool {
	return strings.TrimSpace(task.Model) == "" && strings.TrimSpace(task.TestEndpointMode) == ""
}

// overlayRotatedCredentials 用保存账户行的实时 access/refresh token 覆盖草稿
// 快照里的同名值（仅 oauth/google_oauth、task 绑定保存账户时生效）。显式要
// 测全新 token 的场景走重新授权路由，不经过草稿测试。
func (e *Executor) overlayRotatedCredentials(ctx context.Context, task accounttest.ManualTestTaskRecord, draft *DraftSnapshot) {
	if e.savedAccounts == nil || strings.TrimSpace(task.AccountID) == "" {
		return
	}
	if draft.Type != "oauth" && draft.Type != "google_oauth" {
		return
	}
	if draft.Credentials == nil {
		draft.Credentials = map[string]any{}
	}
	account, err := e.savedAccounts.LoadAccountForTest(ctx, task.AccountID)
	if err != nil || account == nil || len(account.Credentials) == 0 {
		return
	}
	for _, key := range []string{"access_token", "refresh_token"} {
		if value := credentialText(account.Credentials, key); value != "" {
			draft.Credentials[key] = value
		}
	}
}

// resolveView 组装探针视图。failMessage 非空表示配置/定位类失败（fail 无信封）。
func (e *Executor) resolveView(ctx context.Context, task accounttest.ManualTestTaskRecord) (*accountprobe.View, string, error) {
	if task.DraftAccountEncrypted != "" {
		draft, err := DecryptDraft(e.secret, task.DraftAccountEncrypted)
		if err != nil {
			// Node：解密失败 → draftAccount undefined → 回退保存账户路径。
			draft = nil
		}
		if draft != nil {
			if !isGatewaySupportedDraftProtocol(draft.ProtocolCode, draft.ProtocolVersion) {
				return nil, unsupportedGatewayProtocolTestMessage, nil
			}
			// OAuth token 轮换兜底：编辑表单加载的是历史凭据快照，账户后台
			// 轮换（真实流量触发 refresh）后快照里的 access_token 已失效，
			// 上游报 no auth context——组装视图前用账户行实时 token 覆盖。
			e.overlayRotatedCredentials(ctx, task, draft)
			view := draftView(e.secret, draft, task.Model, task.TestEndpointMode)
			// 草稿绑定的代理档案解析为出站 URL：海外上游直连不可达，解析
			// 失败按配置错误 fail（不再静默直连卡满 60s 超时窗口）。
			if draft.ProxyProfileID != "" && e.proxyResolver != nil {
				proxyURL, proxyErr := e.proxyResolver(ctx, draft.ProxyProfileID)
				if proxyErr != nil {
					return nil, fmt.Sprintf("代理档案不可用（%s）：%v", draft.ProxyProfileID, proxyErr), nil
				}
				view.ProxyURL = proxyURL
			}
			return view, "", nil
		}
	}
	if e.savedAccounts == nil {
		return nil, accountMissingMessage, nil
	}
	account, err := e.savedAccounts.LoadAccountForTest(ctx, task.AccountID)
	if err != nil {
		return nil, "", err
	}
	if account == nil {
		return nil, accountMissingMessage, nil
	}
	systemAccountID := firstNonEmpty(task.RequestSystemAccountFilterID, task.RequestSystemAccountID, account.OwnerSystemAccountID, account.SystemAccountID)
	candidate, err := e.savedAccounts.LoadAccountForGroup(ctx, account.BoundGroupID, task.AccountID, systemAccountID)
	if err != nil {
		return nil, "", err
	}
	if candidate == nil {
		return nil, fmt.Sprintf("账户 %s 不在当前分组或凭据不可用，无法执行网关测试", task.AccountID), nil
	}
	view := proberepo.AssembleProbeView(account, candidate)
	if model := strings.TrimSpace(task.Model); model != "" {
		// BUG-0255：人工测试契约（AI账户检查模型与人工测试设计）允许测试
		// 供应商目录内、尚未加入账户支持列表的模型；只覆写 HealthCheckModel
		// 会落回 resolveTestModel 对 SupportedModels 的成员校验而拒绝。钉住
		// ProbeModelOverride 走显式分支跳过该校验（与熔断恢复探测的钉住
		// 语义一致），HealthCheckModel 同步覆写保持结果信封展示本次模型。
		view.ProbeModelOverride = model
		view.HealthCheckModel = model
	}
	if strings.TrimSpace(task.TestEndpointMode) != "" {
		view.HealthCheckEndpointMode = strings.TrimSpace(task.TestEndpointMode)
	}
	return view, "", nil
}

// ---- 结果信封（Node AccountTestResult 的 worker 写回投影）----

type poolItemResult struct {
	KeyIndex   int     `json:"keyIndex"`
	KeyPrefix  *string `json:"keyPrefix,omitempty"`
	KeySuffix  *string `json:"keySuffix,omitempty"`
	Success    bool    `json:"success"`
	StatusCode *int    `json:"statusCode,omitempty"`
	ErrorCode  string  `json:"errorCode,omitempty"`
	Message    string  `json:"message"`
	DurationMs *int64  `json:"durationMs,omitempty"`
}

type apiKeyPoolResult struct {
	Total                int              `json:"total"`
	Tested               int              `json:"tested"`
	SuccessCount         int              `json:"successCount"`
	FailedCount          int              `json:"failedCount"`
	RequiredSuccessCount int              `json:"requiredSuccessCount"`
	Results              []poolItemResult `json:"results"`
}

type testResultEnvelope struct {
	AccountID                 string            `json:"accountId"`
	AccountName               string            `json:"accountName"`
	ProviderCode              string            `json:"providerCode"`
	ProviderProtocolProfileID string            `json:"providerProtocolProfileId,omitempty"`
	ProtocolCode              string            `json:"protocolCode,omitempty"`
	ProtocolVersion           string            `json:"protocolVersion,omitempty"`
	Type                      string            `json:"type"`
	TestKind                  string            `json:"testKind,omitempty"`
	TraceID                   string            `json:"traceId,omitempty"`
	Success                   bool              `json:"success"`
	StatusCode                *int              `json:"statusCode,omitempty"`
	ErrorCode                 string            `json:"errorCode,omitempty"`
	Message                   string            `json:"message"`
	Model                     string            `json:"model,omitempty"`
	TestEndpointMode          string            `json:"testEndpointMode,omitempty"`
	ResponseHeaders           map[string]string `json:"responseHeaders,omitempty"`
	ResponseText              string            `json:"responseText,omitempty"`
	FirstTokenMS              *int64            `json:"firstTokenMs,omitempty"`
	DurationMs                *int64            `json:"durationMs,omitempty"`
	AccountStatus             string            `json:"accountStatus,omitempty"`
	APIKeyPool                *apiKeyPoolResult `json:"apiKeyPool,omitempty"`
}

type builtResult struct {
	Success      bool
	Message      string
	envelopeJSON string
}

// buildResult 组装结果信封并序列化（Node complete/fail 的 result_json）。
func (e *Executor) buildResult(task accounttest.ManualTestTaskRecord, view *accountprobe.View, observation *accountquality.ProbeObservation, poolAttempts []accountprobe.PoolKeyAttempt, startedAt time.Time) builtResult {
	result := observation.Result
	connectionTest := isConnectionTestTask(task)
	testKind := capabilitydomain.TestKindModel
	model := view.HealthCheckModel
	if connectionTest {
		testKind = capabilitydomain.TestKindConnection
		// 连接测试不使用模型；视图里的 HealthCheckModel 只是账户落库的
		// 检查模型（媒体域由写入口派生），不写进结果信封避免误导。
		model = ""
	}
	envelope := &testResultEnvelope{
		AccountID:                 view.AccountID,
		AccountName:               view.AccountName,
		ProviderCode:              view.ProviderCode,
		ProviderProtocolProfileID: view.ProviderProtocolProfileID,
		ProtocolCode:              view.ProtocolCode,
		ProtocolVersion:           view.ProtocolVersion,
		Type:                      view.Type,
		TestKind:                  testKind,
		TraceID:                   result.TraceID,
		Success:                   result.Success,
		StatusCode:                result.StatusCode,
		ErrorCode:                 result.ErrorCode,
		Message:                   result.Message,
		Model:                     model,
		TestEndpointMode:          strings.TrimSpace(task.TestEndpointMode),
		ResponseHeaders:           result.ResponseHeaders,
		ResponseText:              result.ResponseBodyText,
		AccountStatus:             view.Status,
	}
	if result.FirstTokenMS > 0 {
		firstToken := result.FirstTokenMS
		envelope.FirstTokenMS = &firstToken
	}
	durationMS := e.now().Sub(startedAt).Milliseconds()
	envelope.DurationMs = &durationMS
	if len(poolAttempts) > 0 {
		pool := buildPoolSummary(len(view.APIKeyEntries), poolAttempts)
		envelope.APIKeyPool = pool
		envelope.Success = pool.SuccessCount >= 1
		envelope.ErrorCode = ""
		if !envelope.Success {
			envelope.ErrorCode = result.ErrorCode
		}
		envelope.Message = poolTestMessage(pool)
	}
	// 信封字段均为 JSON 安全类型（string/bool/数字/指针），序列化不会失败，
	// 原错误分支不可达，w12h 授权后删除。
	encoded, _ := marshalJSONEnvelope(envelope)
	return builtResult{Success: envelope.Success, Message: envelope.Message, envelopeJSON: encoded}
}

// buildPoolSummary 等价 accountApiKeyPoolSummaryResult 的池投影（tested 为
// 已完成 Key 数，results 按 entry.index 升序）。
func buildPoolSummary(total int, poolAttempts []accountprobe.PoolKeyAttempt) *apiKeyPoolResult {
	items := make([]poolItemResult, 0, len(poolAttempts))
	successCount := 0
	for _, attempt := range poolAttempts {
		result := attempt.Observation.Result
		if result.Success {
			successCount++
		}
		item := poolItemResult{
			KeyIndex:   attempt.Entry.Index,
			KeyPrefix:  keySliceForDisplay(attempt.Entry.Key, 0, 4),
			KeySuffix:  keySliceForDisplay(attempt.Entry.Key, maxInt(0, len(attempt.Entry.Key)-4), len(attempt.Entry.Key)),
			Success:    result.Success,
			StatusCode: result.StatusCode,
			ErrorCode:  result.ErrorCode,
			Message:    result.Message,
		}
		if result.DurationMs > 0 {
			duration := result.DurationMs
			item.DurationMs = &duration
		}
		items = append(items, item)
	}
	return &apiKeyPoolResult{
		Total:                total,
		Tested:               len(items),
		SuccessCount:         successCount,
		FailedCount:          len(items) - successCount,
		RequiredSuccessCount: 1,
		Results:              items,
	}
}

// poolTestMessage 对齐 accountApiKeyPoolTestMessage 文案（逐分支一致）。
func poolTestMessage(pool *apiKeyPoolResult) string {
	if pool.SuccessCount >= 1 {
		skippedCount := pool.Total - pool.Tested
		if skippedCount < 0 {
			skippedCount = 0
		}
		suffix := ""
		if skippedCount > 0 {
			suffix = fmt.Sprintf("，%d 个未测试", skippedCount)
		}
		if pool.FailedCount > 0 {
			return fmt.Sprintf("API Key 池测试通过：已测 %d/%d，%d 个 Key 可用，%d 个 Key 未通过%s",
				pool.Tested, pool.Total, pool.SuccessCount, pool.FailedCount, suffix)
		}
		return fmt.Sprintf("API Key 池测试通过：已测 %d/%d，%d 个 Key 可用%s",
			pool.Tested, pool.Total, pool.SuccessCount, suffix)
	}
	if pool.Tested < pool.Total {
		return fmt.Sprintf("API Key 池测试未完成：0/%d 个 Key 可用", pool.Total)
	}
	return fmt.Sprintf("API Key 池测试未通过：0/%d 个 Key 可用", pool.Total)
}

// reportProgress 对齐 accountDiagnosticAttemptMessage：maxTotalTimeoutMs 取
// 整个分级序列总预算。模型测试按模式取 DiagnosticRetryTimeouts 总和（90s），
// images_json 模式取 ImageDiagnosticRetryTimeouts 单次长预算（120s）；
// 连接测试任务（testKind=connection）按 ConnectivityRetryTimeouts 专用阶梯
// 总和（60s）估算——probe 侧 ConnectivityOnly 优先于 images 长预算档
// （withScheduleForView），进度估算与实际执行预算保持一致。Node 每次尝试写
// 同一消息；Go 在诊断启动前写一次（最终 status_message 等价）。
func reportProgress(report accounttest.ProgressReporter, view *accountprobe.View, connectionTest bool) {
	mode := accountprobe.EndpointMode(strings.TrimSpace(view.HealthCheckEndpointMode))
	total := int64(0)
	if connectionTest {
		for _, timeout := range accountprobe.ConnectivityRetryTimeouts {
			total += timeout.Milliseconds()
		}
	} else {
		for _, timeout := range accountprobe.DiagnosticRetryTimeouts {
			total += timeout.Milliseconds()
		}
		if mode == accountprobe.ModeImagesJSON {
			total = accountprobe.ImageDiagnosticRetryTimeouts[0].Milliseconds()
		}
	}
	report(accounttest.DiagnosticAttemptProgressMessage(total, string(mode)))
}

func keySliceForDisplay(key string, start, end int) *string {
	if key == "" || start < 0 {
		return nil
	}
	if end > len(key) {
		end = len(key)
	}
	if start >= end {
		return nil
	}
	value := key[start:end]
	return &value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func maxInt(left, right int) int {
	if left > right {
		return left
	}
	return right
}
