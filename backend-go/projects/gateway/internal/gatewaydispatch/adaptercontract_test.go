package gatewaydispatch

import (
	"errors"
	"fmt"
	"testing"
)

// mockAdapterContractError 是与具体适配器无关的契约 Mock（调度内核通用化设计
// 5.3 Mock 回归）：内核消费点只依赖 UpstreamAdapterContractError 接口时，
// 任何实现该接口的错误都应被等价识别与读取，无需引用具名适配器错误类型。
type mockAdapterContractError struct {
	accountScoped bool
	statusCode    int
	message       string
	errorType     string
	code          string
}

func (e *mockAdapterContractError) Error() string            { return e.message }
func (e *mockAdapterContractError) IsAccountScoped() bool    { return e.accountScoped }
func (e *mockAdapterContractError) AdapterStatusCode() int   { return e.statusCode }
func (e *mockAdapterContractError) AdapterMessage() string   { return e.message }
func (e *mockAdapterContractError) AdapterErrorType() string { return e.errorType }
func (e *mockAdapterContractError) AdapterErrorCode() string { return e.code }

func TestUpstreamAdapterContractErrorAccountScopedPayload(t *testing.T) {
	scoped := &mockAdapterContractError{message: "覆盖值非法", accountScoped: true}
	var scopedTarget UpstreamAdapterContractError
	if !errors.As(error(scoped), &scopedTarget) {
		t.Fatal("errors.As 未识别账户级适配器错误")
	}
	if !scopedTarget.IsAccountScoped() {
		t.Fatal("账户级 Mock 构造必须经契约报告账户级")
	}

	plain := &mockAdapterContractError{message: "请求体必须是 JSON 对象"}
	var plainTarget UpstreamAdapterContractError
	if !errors.As(error(plain), &plainTarget) {
		t.Fatal("errors.As 未识别适配器错误")
	}
	if plainTarget.IsAccountScoped() {
		t.Fatal("默认构造必须报告非账户级")
	}
}

func TestUpstreamAdapterContractErrorKernelConsumesMock(t *testing.T) {
	// 内核联合判断（isLocalRequestFailure，enginehelpers.go）对契约错误
	// （当前生产唯一实现随 OAuth 账户退场删除，内核仍按接口消费）识别；
	// 其他错误不进入 request_validation 分类。
	mock := &mockAdapterContractError{message: "mock", statusCode: 400}
	if !isLocalRequestFailure(mock) {
		t.Fatal("内核必须仅凭契约接口识别 Mock 适配器错误")
	}
	if !isLocalRequestFailure(fmt.Errorf("包装: %w", mock)) {
		t.Fatal("内核必须经错误链识别 Mock 契约错误")
	}
	if isLocalRequestFailure(errors.New("其他错误")) {
		t.Fatal("非契约错误不得进入 request_validation 分类")
	}

	// errors.As 接口目标命中 Mock 并逐点读取载荷。
	var contractErr UpstreamAdapterContractError
	if !errors.As(error(mock), &contractErr) || contractErr.AdapterStatusCode() != 400 {
		t.Fatal("errors.As 接口目标未命中 Mock 契约错误或载荷不符")
	}
}
