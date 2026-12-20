package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// 两个账户都返回相同标记，只有首选账户配置了追加规则。若换号后沿用
// 前一账户的规则，备用账户也会被拦截，无法收到完整响应。
func TestGatewayChainAccountInspectionRetryIsolated(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			fixture := newChainFixture(t)
			var primaryCalls, backupCalls atomic.Int32
			upstream := func(label string, calls *atomic.Int32) *httptest.Server {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprintf(w, "data: "+`{"id":"chatcmpl-test","object":"chat.completion.chunk","model":"gpt-test","choices":[{"index":0,"delta":{"content":"same-marker-%s"},"finish_reason":null}]}`+"\n\ndata: [DONE]\n\n", label)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"id":"chatcmpl-test","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"same-marker-%s"},"finish_reason":"stop"}]}`, label)
				}))
				t.Cleanup(server.Close)
				return server
			}
			backup := upstream("backup", &backupCalls)
			seedRetryAttemptCountGroupAccounts(t, fixture, fixture.groupID, backup.URL, 1)
			primary := upstream("primary", &primaryCalls)
			chainPointAccountAtUpstream(t, fixture.db, fixture.accountID, primary.URL)
			credentials := mustEncryptCredentials(t, map[string]any{
				"api_key": "sk-upstream-account-key",
				"response_inspection_rules": []any{map[string]any{
					"enabled": true, "name": "本账户输出检查", "priority": 10,
					"match":  map[string]any{"outputTextIncludes": []string{"same-marker"}},
					"action": "retry_next_account",
				}},
			})
			if _, err := fixture.db.Exec(fixtureBind("UPDATE accounts SET credentials_encrypted = ?, super_priority_enabled = 1 WHERE id = ?"), credentials, fixture.accountID); err != nil {
				t.Fatal(err)
			}
			chain, shutdown, err := composeGatewayChain(chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, filepath.Join(t.TempDir(), "spool")))
			if err != nil {
				t.Fatal(err)
			}
			defer shutdown()
			server := httptest.NewServer(chain)
			defer server.Close()
			status, raw := chainV1ChatRequest(t, server.URL, fixture.apiKeySecret,
				fmt.Sprintf(`{"model":"gpt-test","stream":%t,"messages":[{"role":"user","content":"你好"}]}`, stream))
			if primaryCalls.Load() != 1 || backupCalls.Load() != 1 || status != http.StatusOK ||
				!strings.Contains(raw, "same-marker-backup") || strings.Contains(raw, "same-marker-primary") {
				t.Fatalf("primary=%d backup=%d status=%d response=%s", primaryCalls.Load(), backupCalls.Load(), status, raw)
			}
		})
	}
}
