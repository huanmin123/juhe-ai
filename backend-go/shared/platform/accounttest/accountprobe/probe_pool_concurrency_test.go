package accountprobe

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
)

type poolRoundTripFunc func(*http.Request) (*http.Response, error)

func (f poolRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type poolOnCloseReadCloser struct {
	io.ReadCloser
	onClose func()
}

func (c *poolOnCloseReadCloser) Close() error {
	err := c.ReadCloser.Close()
	if c.onClose != nil {
		c.onClose()
	}
	return err
}

// TestProbePoolDetailedBoundedThreeConcurrencyAndBackfill 验证多 Key 池模型测试：
//   - 4 把 Key 并发度上限为 3（同时最多 3 把在途，不会放行第 4 把）；
//   - 任一在途 Key 完成后立即补位第 4 把（不等整波结束）；
//   - 最终 attempts 仍严格按 Entry.Index 升序输出。
func TestProbePoolDetailedBoundedThreeConcurrencyAndBackfill(t *testing.T) {
	var inflight, peak, started atomic.Int32
	threeInFlight := make(chan struct{})
	var threeOnce sync.Once
	fourthStarted := make(chan struct{})
	var fourthOnce sync.Once
	releaseFirst := make(chan struct{})
	releaseRest := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inflight.Add(1)
		defer inflight.Add(-1)
		for {
			old := peak.Load()
			if cur <= old || peak.CompareAndSwap(old, cur) {
				break
			}
		}
		if cur == 3 {
			threeOnce.Do(func() { close(threeInFlight) })
		}
		seq := started.Add(1)
		if seq == 4 {
			fourthOnce.Do(func() { close(fourthStarted) })
		}

		switch r.Header.Get("Authorization") {
		case "Bearer sk-0":
			select {
			case <-releaseFirst:
			case <-r.Context().Done():
				return
			}
		case "Bearer sk-3":
			// 补位进来的第 4 把直接返回 401。
		default:
			select {
			case <-releaseRest:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_api_key","message":"bad key"}}`))
	}))
	defer server.Close()

	view := probeView(server.URL)
	view.APIKeyEntries = []KeyEntry{
		{Key: "sk-0", Fingerprint: "fp-0", Index: 0},
		{Key: "sk-1", Fingerprint: "fp-1", Index: 1},
		{Key: "sk-2", Fingerprint: "fp-2", Index: 2},
		{Key: "sk-3", Fingerprint: "fp-3", Index: 3},
	}
	service := w7cService(t, &fakeSource{view: view}, []time.Duration{5 * time.Second}, 0)

	type probeOutcome struct {
		obs      any
		attempts []PoolKeyAttempt
		err      error
	}
	done := make(chan probeOutcome, 1)
	go func() {
		obs, attempts, err := service.ManualDiagnostics(context.Background(), view, false)
		done <- probeOutcome{obs: obs, attempts: attempts, err: err}
	}()

	select {
	case <-threeInFlight:
	case <-time.After(2 * time.Second):
		close(releaseFirst)
		close(releaseRest)
		t.Fatalf("前 3 把 Key 未形成 3 并发: started=%d peak=%d", started.Load(), peak.Load())
	}

	// 保持 3 把在途时，第 4 把不得启动。
	time.Sleep(30 * time.Millisecond)
	if got := started.Load(); got != 3 {
		close(releaseFirst)
		close(releaseRest)
		t.Fatalf("并发上限应限制为 3，实际已启动 %d 把 Key", got)
	}
	if got := peak.Load(); got != 3 {
		close(releaseFirst)
		close(releaseRest)
		t.Fatalf("峰值并发 = %d, want 3", got)
	}

	// 仅释放第 1 把（sk-1 / sk-2 仍在阻塞），验证第 4 把立即补位。
	close(releaseFirst)
	select {
	case <-fourthStarted:
	case <-time.After(2 * time.Second):
		close(releaseRest)
		t.Fatal("单 Key 完成后未立即补位第 4 把 Key")
	}
	if got := peak.Load(); got > 3 {
		close(releaseRest)
		t.Fatalf("补位后峰值并发超出上限 3: peak=%d", got)
	}

	close(releaseRest)
	outcome := <-done
	if outcome.err != nil {
		t.Fatalf("池诊断失败: %v", outcome.err)
	}
	if len(outcome.attempts) != 4 {
		t.Fatalf("attempts 数量 = %d, want 4", len(outcome.attempts))
	}
	for i, attempt := range outcome.attempts {
		if attempt.Entry.Index != i {
			t.Fatalf("attempts[%d].Index = %d, want %d（必须按原升序输出）", i, attempt.Entry.Index, i)
		}
	}
}

// TestProbePoolDetailedWinnerCancelsSiblingsWithoutPollutingFailedCount 验证防污染守卫：
//   - winner 胜出前已完成 HTTP 401 失败的 Key（sk-0，UpstreamStatus=401）保留在 attempts；
//   - winner（sk-1）胜出后被 cancelStage() 中断的在途兄弟（sk-2，UpstreamStatus=0）不得写入 attempts，
//     避免 transportFailureFromError 把 context.Canceled 归类为 connection 污染 FailedCount；
//   - 尚未开始的 Key（sk-3）不计入 attempts。
func TestProbePoolDetailedWinnerCancelsSiblingsWithoutPollutingFailedCount(t *testing.T) {
	t.Run("保留胜出前真实HTTP失败并过滤被取消兄弟", func(t *testing.T) {
		key0Closed := make(chan struct{})
		var key0Once sync.Once
		key2InFlight := make(chan struct{})
		var key2Once sync.Once
		releaseServer := make(chan struct{})

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("Authorization") {
			case "Bearer sk-0":
				w.Header().Set("content-type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"invalid_api_key","message":"bad key"}}`))
			case "Bearer sk-1":
				raw, _ := io.ReadAll(r.Body)
				// 等 sk-0 完成 401 且 sk-2 已进入在途挂起后，再让 sk-1 胜出。
				select {
				case <-key0Closed:
				case <-r.Context().Done():
					return
				}
				select {
				case <-key2InFlight:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("content-type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + challengeAnswerFromBody(raw) + `"},"finish_reason":"stop"}]}`))
			case "Bearer sk-2":
				// 尚未回写状态码即阻塞，直到被 winner 取消。
				key2Once.Do(func() { close(key2InFlight) })
				select {
				case <-r.Context().Done():
				case <-releaseServer:
				}
			default:
				select {
				case <-r.Context().Done():
				case <-releaseServer:
				}
			}
		}))
		// LIFO：先释放挂起 handler，再关闭 httptest.Server。
		defer server.Close()
		defer close(releaseServer)

		baseTransport := http.DefaultTransport
		client := &http.Client{
			Transport: poolRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				resp, err := baseTransport.RoundTrip(req)
				if err == nil && resp != nil && req.Header.Get("Authorization") == "Bearer sk-0" {
					resp.Body = &poolOnCloseReadCloser{
						ReadCloser: resp.Body,
						onClose:    func() { key0Once.Do(func() { close(key0Closed) }) },
					}
				}
				return resp, err
			}),
		}

		view := probeView(server.URL)
		view.APIKeyEntries = []KeyEntry{
			{Key: "sk-0", Fingerprint: "fp-0", Index: 0},
			{Key: "sk-1", Fingerprint: "fp-1", Index: 1},
			{Key: "sk-2", Fingerprint: "fp-2", Index: 2},
			{Key: "sk-3", Fingerprint: "fp-3", Index: 3},
		}
		service, err := NewService(Options{
			Source:        &fakeSource{view: view},
			Secret:        "pool-guard-secret",
			Client:        client,
			Now:           testNowNow,
			RetryTimeouts: []time.Duration{5 * time.Second},
		})
		if err != nil {
			t.Fatal(err)
		}

		winner, attempts, err := service.ManualDiagnostics(context.Background(), view, false)
		if err != nil {
			t.Fatalf("池诊断不应报错: %v", err)
		}
		if winner == nil || !winner.Result.Success {
			t.Fatalf("winner 应成功: %+v", winner)
		}
		if len(attempts) != 2 {
			t.Fatalf("应仅记录 sk-0(401) 与 sk-1(200)，被取消兄弟 sk-2 不得写入 attempts: got %d (%+v)", len(attempts), attempts)
		}
		if attempts[0].Entry.Index != 0 || attempts[0].Observation.Result.Success || attempts[0].Observation.Evidence.UpstreamStatus != http.StatusUnauthorized {
			t.Fatalf("attempts[0] 应为 sk-0 真实 401 失败: %+v", attempts[0])
		}
		if attempts[1].Entry.Index != 1 || !attempts[1].Observation.Result.Success {
			t.Fatalf("attempts[1] 应为 sk-1 成功: %+v", attempts[1])
		}
	})

	t.Run("无前置失败时被取消兄弟零失败污染", func(t *testing.T) {
		var hangingReady atomic.Int32
		bothHanging := make(chan struct{})
		var bothOnce sync.Once
		releaseServer := make(chan struct{})

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer sk-0" {
				raw, _ := io.ReadAll(r.Body)
				select {
				case <-bothHanging:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("content-type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + challengeAnswerFromBody(raw) + `"},"finish_reason":"stop"}]}`))
				return
			}
			if hangingReady.Add(1) == 2 {
				bothOnce.Do(func() { close(bothHanging) })
			}
			select {
			case <-r.Context().Done():
			case <-releaseServer:
			}
		}))
		defer server.Close()
		defer close(releaseServer)

		view := probeView(server.URL)
		view.APIKeyEntries = []KeyEntry{
			{Key: "sk-0", Fingerprint: "fp-0", Index: 0},
			{Key: "sk-1", Fingerprint: "fp-1", Index: 1},
			{Key: "sk-2", Fingerprint: "fp-2", Index: 2},
		}
		service := w7cService(t, &fakeSource{view: view}, []time.Duration{5 * time.Second}, 0)

		winner, attempts, err := service.ManualDiagnostics(context.Background(), view, false)
		if err != nil {
			t.Fatalf("池诊断不应报错: %v", err)
		}
		if winner == nil || !winner.Result.Success {
			t.Fatalf("winner 应成功: %+v", winner)
		}
		if len(attempts) != 1 || attempts[0].Entry.Index != 0 || !attempts[0].Observation.Result.Success {
			t.Fatalf("被取消的兄弟 Key 不得污染 FailedCount/attempts: %+v", attempts)
		}
	})

	t.Run("父上下文取消必须返回ctx.Err", func(t *testing.T) {
		inFlight := make(chan struct{})
		var once sync.Once
		releaseServer := make(chan struct{})

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { close(inFlight) })
			select {
			case <-r.Context().Done():
			case <-releaseServer:
			}
		}))
		defer server.Close()
		defer close(releaseServer)

		view := probeView(server.URL)
		view.APIKeyEntries = []KeyEntry{
			{Key: "sk-0", Fingerprint: "fp-0", Index: 0},
			{Key: "sk-1", Fingerprint: "fp-1", Index: 1},
		}
		service := w7cService(t, &fakeSource{view: view}, []time.Duration{5 * time.Second}, 0)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-inFlight
			cancel()
		}()
		obs, attempts, err := service.ManualDiagnostics(ctx, view, false)
		if !errors.Is(err, context.Canceled) || obs != nil || attempts != nil {
			t.Fatalf("父 ctx 取消必须返回 nil, nil, context.Canceled: obs=%+v attempts=%+v err=%v", obs, attempts, err)
		}
	})
}

// TestProbePoolDetailedConnectivityOnlyStaysSerial 验证连接测试多 Key 池严格保持串行（并发度 1）。
func TestProbePoolDetailedConnectivityOnlyStaysSerial(t *testing.T) {
	var inflight, peak atomic.Int32
	var seenMu sync.Mutex
	var seenOrder []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inflight.Add(1)
		defer inflight.Add(-1)
		for {
			old := peak.Load()
			if cur <= old || peak.CompareAndSwap(old, cur) {
				break
			}
		}
		auth := r.Header.Get("Authorization")
		seenMu.Lock()
		seenOrder = append(seenOrder, auth)
		seenMu.Unlock()
		time.Sleep(20 * time.Millisecond)

		if auth == "Bearer sk-2" {
			// images_json 400 为连接测试预期拒绝码（判定通过）。
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"prompt required"}}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_api_key","message":"bad key"}}`))
	}))
	defer server.Close()

	view := connectivityView(server.URL, ModeImagesJSON, "img-model")
	view.ConnectionPresetCode = contracts.PresetGPTOpenAIV1
	view.APIKeyEntries = []KeyEntry{
		{Key: "sk-0", Fingerprint: "fp-0", Index: 0},
		{Key: "sk-1", Fingerprint: "fp-1", Index: 1},
		{Key: "sk-2", Fingerprint: "fp-2", Index: 2},
		{Key: "sk-3", Fingerprint: "fp-3", Index: 3},
	}
	service := w7cService(t, &fakeSource{view: view}, nil, 0)

	var progresses []StageProgress
	obs, attempts, err := service.ManualConnectivityDiagnosticsWithProgress(context.Background(), view, false, func(p StageProgress) {
		progresses = append(progresses, p)
	})
	if err != nil {
		t.Fatalf("连接测试不应报错: %v", err)
	}
	if obs == nil || !obs.Result.Success {
		t.Fatalf("sk-2 应胜出: %+v", obs)
	}
	if got := peak.Load(); got != 1 {
		t.Fatalf("连接测试多 Key 必须严格串行，实测并发峰值 = %d", got)
	}
	wantOrder := []string{"Bearer sk-0", "Bearer sk-1", "Bearer sk-2"}
	if len(seenOrder) != len(wantOrder) {
		t.Fatalf("连接测试访问顺序 = %v, want %v", seenOrder, wantOrder)
	}
	for i := range wantOrder {
		if seenOrder[i] != wantOrder[i] {
			t.Fatalf("连接测试访问顺序[%d] = %q, want %q", i, seenOrder[i], wantOrder[i])
		}
	}
	if len(attempts) != 3 || attempts[0].Entry.Index != 0 || attempts[1].Entry.Index != 1 || attempts[2].Entry.Index != 2 {
		t.Fatalf("attempts = %+v", attempts)
	}
	if len(progresses) != 1 || progresses[0].Stage != 1 || progresses[0].TotalStages != 3 || !progresses[0].ConnectivityOnly {
		t.Fatalf("阶段进度回调不符: %+v", progresses)
	}
}

// TestManualDiagnosticsWithProgressStageCallbackOncePerStage 验证外层 stage 顶层每阶段最多触发一次回调
// （多 Key 池不会按 Key 次数重复触发）。
func TestManualDiagnosticsWithProgressStageCallbackOncePerStage(t *testing.T) {
	var stageCalls atomic.Int32
	client := &http.Client{
		Transport: poolRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			n := stageCalls.Add(1)
			// 前 3 次调用（stage 1 的 3 把 Key）均超时，第 4 次（stage 2）返回成功。
			if n <= 3 {
				return nil, w7cTimeoutError{}
			}
			raw, _ := io.ReadAll(req.Body)
			body := `{"choices":[{"message":{"content":"` + challengeAnswerFromBody(raw) + `"},"finish_reason":"stop"}]}`
			return &http.Response{
				StatusCode:    http.StatusOK,
				Body:          io.NopCloser(strings.NewReader(body)),
				Header:        http.Header{"Content-Type": []string{"application/json"}},
				ContentLength: int64(len(body)),
				Request:       req,
			}, nil
		}),
	}

	view := probeView("https://stage-progress.invalid")
	view.APIKeyEntries = []KeyEntry{
		{Key: "sk-0", Fingerprint: "fp-0", Index: 0},
		{Key: "sk-1", Fingerprint: "fp-1", Index: 1},
		{Key: "sk-2", Fingerprint: "fp-2", Index: 2},
	}
	service, err := NewService(Options{
		Source:        &fakeSource{view: view},
		Secret:        "progress-secret",
		Client:        client,
		Now:           testNowNow,
		RetryTimeouts: DiagnosticRetryTimeouts,
	})
	if err != nil {
		t.Fatal(err)
	}

	var stages []StageProgress
	obs, _, err := service.ManualDiagnosticsWithProgress(context.Background(), view, false, func(p StageProgress) {
		stages = append(stages, p)
	})
	if err != nil {
		t.Fatalf("诊断失败: %v", err)
	}
	if obs == nil || !obs.Result.Success {
		t.Fatalf("第 2 阶段应成功: %+v", obs)
	}
	if len(stages) != 2 {
		t.Fatalf("每阶段只能触发一次回调，实测 = %+v", stages)
	}
	if stages[0].Stage != 1 || stages[0].TotalStages != 3 || stages[0].StageTimeout != 20*time.Second || stages[0].TotalBudget != 90*time.Second || stages[0].ConnectivityOnly {
		t.Fatalf("stage 1 进度不符: %+v", stages[0])
	}
	if stages[1].Stage != 2 || stages[1].TotalStages != 3 || stages[1].StageTimeout != 30*time.Second || stages[1].TotalBudget != 90*time.Second || stages[1].ConnectivityOnly {
		t.Fatalf("stage 2 进度不符: %+v", stages[1])
	}
}
