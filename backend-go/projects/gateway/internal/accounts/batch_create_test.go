package accounts

// 批量创建（POST /accounts/batch）回归（AI账户多key退役与批量多账户创建设计
// §6）：整批原子创建 N 个编号单 Key 账户、预校验（Key 列表 / 逐把校验 /
// 编号名唯一性）整批拒绝、单 Key 等价普通创建、配额中途失败整批回滚。

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

func TestMergeBatchCreateAPIKeys(t *testing.T) {
	// 表单 credentials.api_key 与 apiKeys 合并 + trim + 保序去重。
	input := CreateInput{Credentials: Credentials{"api_key": " sk-1 "}}
	keys, err := mergeBatchCreateAPIKeys(input, []any{"sk-2", "sk-1", " sk-2 ", "sk-3"})
	if err != nil || len(keys) != 3 || keys[0] != "sk-1" || keys[1] != "sk-2" || keys[2] != "sk-3" {
		t.Fatalf("合并去重不一致：%v %v", keys, err)
	}
	// 仅 apiKeys 列表。
	keys, err = mergeBatchCreateAPIKeys(CreateInput{}, []any{" sk-a ", "sk-a"})
	if err != nil || len(keys) != 1 || keys[0] != "sk-a" {
		t.Fatalf("仅列表合并不一致：%v %v", keys, err)
	}
	// 非字符串元素拒绝。
	if _, err := mergeBatchCreateAPIKeys(CreateInput{}, []any{float64(1)}); err == nil ||
		!strings.Contains(err.Error(), "apiKeys 必须是字符串数组") {
		t.Fatalf("非字符串元素：%v", err)
	}
	// 超过单批上限拒绝（account_batch_key_invalid）。
	many := []any{}
	for index := 0; index < AccountBatchCreateLimit; index++ {
		many = append(many, "sk-"+strings.Repeat("k", 8)+"-"+string(rune('a'+index)))
	}
	keys, err = mergeBatchCreateAPIKeys(CreateInput{}, many)
	if err != nil || len(keys) != AccountBatchCreateLimit {
		t.Fatalf("上限内应通过：%v %v", err, len(keys))
	}
	_, err = mergeBatchCreateAPIKeys(CreateInput{}, append(many, "sk-extra-0000000000"))
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Code != AccountBatchKeyInvalidCode ||
		!strings.Contains(validation.Message, "单次批量创建最多") {
		t.Fatalf("超限应拒绝：%v", err)
	}
}

func TestBatchCreateNumberedNames(t *testing.T) {
	names := batchCreateNumberedNames("multi", 3)
	if len(names) != 3 || names[0] != "multi-1" || names[1] != "multi-2" || names[2] != "multi-3" {
		t.Fatalf("编号名不一致：%v", names)
	}
	// 基础名超长：按名称长度上限截断，编号后缀完整保留（总长 ≤ 上限）。
	long := strings.Repeat("长", maxAccountNameLength)
	truncated := batchCreateNumberedNames(long, 2)
	if len(truncated) != 2 {
		t.Fatalf("截断数量不一致：%v", truncated)
	}
	for index, name := range truncated {
		suffix := "-" + string(rune('1'+index))
		if !strings.HasSuffix(name, suffix) {
			t.Fatalf("编号后缀应保留：%v", truncated)
		}
		if len([]rune(name)) > maxAccountNameLength {
			t.Fatalf("截断后总长超限：%q（%d）", name, len([]rune(name)))
		}
	}
	if truncated[0] == truncated[1] {
		t.Fatal("截断后批内编号名仍须互异")
	}
}

func TestAssertBatchCreateAPIKeys(t *testing.T) {
	if err := assertBatchCreateAPIKeys([]string{"sk-a", "sk-b"}); err != nil {
		t.Fatalf("合法 key 应通过：%v", err)
	}
	err := assertBatchCreateAPIKeys([]string{"sk-a", "", strings.Repeat("k", accountCredentialSecretMaxBytes+1)})
	var batchValidation *BatchCreateError
	if !errors.As(err, &batchValidation) || batchValidation.Code != AccountBatchKeyInvalidCode {
		t.Fatalf("逐把校验应拒绝：%v", err)
	}
	if !strings.Contains(batchValidation.Message, "第 2 个 API Key 不能为空") ||
		!strings.Contains(batchValidation.Message, "第 3 个") {
		t.Fatalf("逐条错误应带序号：%s", batchValidation.Message)
	}
	// 结构化载荷：KeyErrors 携带 0 起序号与原因（前端按 index 渲染「第 N 把」）。
	if len(batchValidation.KeyErrors) != 2 ||
		batchValidation.KeyErrors[0].Index != 1 || batchValidation.KeyErrors[0].Message != "API Key 不能为空" ||
		batchValidation.KeyErrors[1].Index != 2 || batchValidation.KeyErrors[1].Message == "" {
		t.Fatalf("KeyErrors 载荷不符：%+v", batchValidation.KeyErrors)
	}
}

func TestBatchCreateAccountsHTTP(t *testing.T) {
	batchBody := func(name, credentialsJSON, apiKeysJSON string) string {
		return `{"providerCode":"gpt","name":"` + name + `","protocolFamily":"openai",
			"baseUrl":"https://api.openai.com/v1","credentials":` + credentialsJSON + `,
			"apiKeys":` + apiKeysJSON + `,
			"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"healthCheckModel":"gpt-4o-mini"}`
	}

	t.Run("整批创建编号账户", func(t *testing.T) {
		env := newTestEnv(t)
		adminID := env.login(t, "root", "root-pass", "super_admin")
		env.seedProviderAndDefaultGroup(t, adminID)

		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch",
			batchBody("multi", `{"base_url":"https://api.openai.com/v1"}`, `[" sk-1 ","sk-2","sk-1","sk-3"]`))
		if code != http.StatusCreated {
			t.Fatalf("批量创建失败：%d %v", code, payload)
		}
		data := dataMap(t, payload)
		accounts := data["accounts"].([]any)
		if len(accounts) != 3 {
			t.Fatalf("应创建 3 个账户（apiKeys 去重后）：%v", data)
		}
		for index, item := range accounts {
			record := item.(map[string]any)
			wantName := "multi-" + string(rune('1'+index))
			if record["name"] != wantName {
				t.Fatalf("编号名不一致：%v", record)
			}
			if record["id"] == nil || record["status"] == nil || record["configRevision"] == nil {
				t.Fatalf("响应摘要字段缺失：%v", record)
			}
		}
		// 各账户唯一 api_key + 共享 base_url；客户端默认 API Key 预置与
		// pending_test 由单创建链承接（CreateBatch 复用 createInTx）。
		for index, key := range []string{"sk-1", "sk-2", "sk-3"} {
			name := "multi-" + string(rune('1'+index))
			id := env.queryCell(t, `SELECT id FROM accounts WHERE name = ?`, name)
			var credentials Credentials
			if err := DecryptJSON(testSecret, env.queryCell(t, `SELECT credentials_encrypted FROM accounts WHERE id = ?`, id), &credentials); err != nil {
				t.Fatal(err)
			}
			if credentials["api_key"] != key || credentials["base_url"] != "https://api.openai.com/v1" {
				t.Fatalf("账户 %s 凭据不一致：%v", name, credentials)
			}
			for _, stale := range []string{"api_keys", "api_key_strategy", "api_key_weights"} {
				if _, exists := credentials[stale]; exists {
					t.Fatalf("退役池键 %s 不应落库：%v", stale, credentials)
				}
			}
		}
		if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE system_account_id = ?`, adminID); got != 3 {
			t.Fatalf("落库数量不一致：%d", got)
		}
		// 批内账户共享同一分组绑定（与普通创建一致落 group_accounts）。
		if got := env.count(t, `SELECT COUNT(*) FROM group_accounts ga
			JOIN accounts a ON a.id = ga.account_id WHERE a.system_account_id = ?`, adminID); got != 3 {
			t.Fatalf("分组绑定数量不一致：%d", got)
		}
	})

	t.Run("单 key 等价普通创建", func(t *testing.T) {
		env := newTestEnv(t)
		adminID := env.login(t, "root", "root-pass", "super_admin")
		env.seedProviderAndDefaultGroup(t, adminID)

		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch",
			batchBody("single", `{"base_url":"https://api.openai.com/v1"}`, `["sk-only"]`))
		if code != http.StatusCreated {
			t.Fatalf("单 key 批量创建失败：%d %v", code, payload)
		}
		data := dataMap(t, payload)
		// 单 key 走单创建链（等价 POST /accounts 响应，不包 accounts 列表，
		// 只回 id/status/configRevision）。
		if _, hasList := data["accounts"]; hasList {
			t.Fatalf("单 key 应走单创建形态：%v", data)
		}
		if data["id"] == nil || data["status"] != "pending_test" || data["configRevision"] == nil {
			t.Fatalf("单 key 响应摘要字段缺失：%v", data)
		}
		// 单 key 不加编号，等价 POST /accounts 响应。
		if got := env.queryCell(t, `SELECT name FROM accounts WHERE name = 'single'`); got != "single" {
			t.Fatalf("单 key 不应加编号：%q", got)
		}
		if got := env.queryCell(t, `SELECT credentials_encrypted FROM accounts WHERE name = 'single'`); got == "" {
			t.Fatal("单 key 账户未落库")
		}
	})

	t.Run("名称冲突整批拒绝不落库", func(t *testing.T) {
		env := newTestEnv(t)
		adminID := env.login(t, "root", "root-pass", "super_admin")
		env.seedProviderAndDefaultGroup(t, adminID)
		env.seedAccount(t, "acc-batch-conflict", adminID, "multi-2", "active")

		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch",
			batchBody("multi", `{"base_url":"https://api.openai.com/v1"}`, `["sk-1","sk-2","sk-3"]`))
		if code != http.StatusBadRequest {
			t.Fatalf("名称冲突应整批拒绝：%d %v", code, payload)
		}
		message, _ := payload["message"].(string)
		if message == "" {
			t.Fatalf("冲突响应缺少 message：%v", payload)
		}
		if code := payload["code"]; code != AccountBatchNameConflictCode {
			t.Fatalf("冲突响应应携带错误码：%v", payload)
		}
		if !strings.Contains(message, "multi-2") {
			t.Fatalf("应返回全部冲突名：%v", payload)
		}
		if !strings.Contains(message, "批量创建的账户名称与现有账户冲突") {
			t.Fatalf("冲突文案不一致：%v", payload)
		}
		// 整批拒绝不落任何行（预校验先于 createInTx）。
		if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name LIKE 'multi-%'`); got != 1 {
			t.Fatalf("冲突整批拒绝不应落库：%d", got)
		}
	})

	t.Run("逐把 key 校验整批拒绝", func(t *testing.T) {
		env := newTestEnv(t)
		adminID := env.login(t, "root", "root-pass", "super_admin")
		env.seedProviderAndDefaultGroup(t, adminID)

		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch",
			batchBody("badkeys", `{"base_url":"https://api.openai.com/v1"}`, `["sk-1","", "sk-3"]`))
		if code != http.StatusBadRequest {
			t.Fatalf("非法 key 应整批拒绝：%d %v", code, payload)
		}
		if message, _ := payload["message"].(string); !strings.Contains(message, "第 2 个 API Key 不能为空") {
			t.Fatalf("逐条错误应带序号：%v", payload)
		}
		if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name LIKE 'badkeys-%'`); got != 0 {
			t.Fatalf("校验失败不应落库：%d", got)
		}
	})

	t.Run("配额中途失败整批回滚", func(t *testing.T) {
		env := newTestEnv(t)
		owner := env.login(t, "owner-batch-limit", "owner-pass", "super_admin")
		// 上限 2：已有 1 个账户占位 → 批量第 1 个成功后配额满，第 2 个失败，
		// 整批事务回滚（任一失败无部分成功形态）。
		limit := int64(2)
		env.exec(t, `UPDATE system_accounts SET ai_account_limit = ? WHERE id = ?`, limit, owner)
		env.seedProviderAndDefaultGroup(t, owner)
		env.seedAccount(t, "acc-batch-existing", owner, "existing", "active")

		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch",
			batchBody("rollback", `{"base_url":"https://api.openai.com/v1"}`, `["sk-1","sk-2"]`))
		if code != http.StatusBadRequest {
			t.Fatalf("配额超限应拒绝：%d %v", code, payload)
		}
		if message, _ := payload["message"].(string); !strings.Contains(message, "AI 账户数量已达到限制") {
			t.Fatalf("应透出配额错误：%v", payload)
		}
		// 第 1 个账户的成功写入必须随事务回滚。
		if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name LIKE 'rollback-%'`); got != 0 {
			t.Fatalf("整批回滚后不应有落库行：%d", got)
		}
		if got := env.count(t, `SELECT COUNT(*) FROM account_health_jobs_input_versions`); got != 0 {
			t.Fatalf("回滚后不应残留 J1 版本行：%d", got)
		}
	})

	t.Run("0 把 key 走单创建缺 key 错误", func(t *testing.T) {
		env := newTestEnv(t)
		adminID := env.login(t, "root", "root-pass", "super_admin")
		env.seedProviderAndDefaultGroup(t, adminID)

		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch",
			batchBody("nokeys", `{"base_url":"https://api.openai.com/v1"}`, `[]`))
		if code != http.StatusBadRequest {
			t.Fatalf("缺 key 应拒绝：%d %v", code, payload)
		}
		if message, _ := payload["message"].(string); !strings.Contains(message, "API Key不能为空") {
			t.Fatalf("应透出缺 key 错误：%v", payload)
		}
	})
}

func TestBatchCreateRollbackUsesStore(t *testing.T) {
	// 配额回滚用例的直接 Store 形态补充：验证 CreateBatch 在第 N 个账户失败
	// 时整批返回错误且首个账户不落库（HTTP 用例的同语义下沉验证）。
	env := newTestEnv(t)
	owner := "owner-batch-store"
	limit := int64(2)
	env.seedOwnerWithLimit(t, owner, &limit)
	env.seedProviderAndDefaultGroup(t, owner)
	env.seedAccount(t, "acc-batch-store", owner, "existing", "active")

	input := CreateInput{
		ProviderCode:        "gpt",
		Name:                "store-rollback",
		BaseURL:             "https://api.openai.com/v1",
		Credentials:         Credentials{"base_url": "https://api.openai.com/v1"},
		SupportedModelItems: []accountscore.SupportedModelInput{{Model: "gpt-4o-mini", MatchMode: accountscore.SupportMatchModeExact}},
		HealthCheckModel:    strPtr("gpt-4o-mini"),
	}
	if _, err := env.store.CreateBatch(context.Background(), input, []string{"sk-1", "sk-2"},
		AccessScope{ViewerID: owner}); err == nil {
		t.Fatal("配额超限应拒绝整批")
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name LIKE 'store-rollback%'`); got != 0 {
		t.Fatalf("整批回滚后不应有落库行：%d", got)
	}
}
