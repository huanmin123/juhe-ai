package circuitstore

// T285③ 的 API Key 池隔离白名单测试（TestAPIKeyPoolIsolationWhitelist）已随
// 账户多 key 退役删除（2026-12-10）：apiKeyPoolIsolationEnabled 与
// account_api_key_runtime_states 表（schema rev46 DROP）一并退役，池隔离判定
// 不复存在；xAI/Kimi 账户按账户唯一凭据参与既有账户级运行态。
