package modelcheckprobe

import (
	"reflect"
	"testing"
)

// ---- 证据形状构造器（与生产 Evaluate*/quiz.go 输出形状对齐） ----

func passedBasicEvidence() map[string]any {
	return map[string]any{"success": true, "matchedModel": true, "modelMismatch": false, "responseModel": "gpt-5.6-sol", "expectedModel": "gpt-5.6-sol", "outputMatches": true}
}

func passedBasicItem() Evaluation {
	return Evaluation{Kind: "protocol_basic", Status: "passed", Evidence: passedBasicEvidence()}
}

func quizPassedItem(questionID string) Evaluation {
	return Evaluation{Kind: "custom_quiz", Status: "passed", Evidence: map[string]any{"questionId": questionID, "questionTitle": "题", "verdict": "pass", "reason": "通过"}}
}

func quizFailedItem(questionID string) Evaluation {
	return Evaluation{Kind: "custom_quiz", Status: "failed", Evidence: map[string]any{"questionId": questionID, "questionTitle": "题", "verdict": "fail", "reason": "不符"}}
}

func quizUnavailableItem() Evaluation {
	return Evaluation{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"evidenceInsufficient": true, "excludedFromScoring": true, "reason": "quiz_questions_unavailable"}}
}

func quizUnattemptedItem(questionID string) Evaluation {
	return Evaluation{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"questionId": questionID, "questionTitle": "题", "reason": "题库家族已在前序题目终止，本题未执行", "unattempted": true, "familyTerminal": true, "evidenceInsufficient": true, "excludedFromScoring": true}}
}

func quizRequestFailureItem(questionID string) Evaluation {
	return Evaluation{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"questionId": questionID, "questionTitle": "题", "success": false, "requestFailure": true, "excludedFromScoring": true, "evidenceInsufficient": true}}
}

// terminalCoreEvidence 复刻 requestFailureEvaluation 在重试边界耗尽后的
// 终态请求失败证据形状（evaluation.go：requestFailure+terminalFailure）。
func terminalCoreEvidence() map[string]any {
	return map[string]any{
		"success":              false,
		"requestFailure":       true,
		"terminalFailure":      true,
		"excludedFromScoring":  true,
		"evidenceInsufficient": true,
	}
}

// timeoutCoreEvidence 复刻核心协议超时终态证据（terminalFailure + 超时原文）。
func timeoutCoreEvidence() map[string]any {
	return map[string]any{
		"success":              false,
		"requestFailure":       true,
		"terminalFailure":      true,
		"excludedFromScoring":  true,
		"evidenceInsufficient": true,
		"error":                TimeoutPenaltyProbeError,
	}
}

// ---- 题库唯一质量分公式 ----

func TestSummarizeChecksQuizScoreFormula(t *testing.T) {
	t.Run("无题库无分固定 uncertain", func(t *testing.T) {
		got := SummarizeChecks([]Evaluation{passedBasicItem()}, false, "quick")
		if got.Level != "uncertain" || got.ScoreAvailable || got.ScoreComplete || got.Score != 0 || got.MaxScore != 0 || got.ScoreBasis != "" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("一题通过得满分", func(t *testing.T) {
		got := SummarizeChecks([]Evaluation{passedBasicItem(), quizPassedItem("q1")}, false, "quick")
		if got.Score != 100 || got.MaxScore != 100 || !got.ScoreAvailable || !got.ScoreComplete || got.ScoreBasis != "custom_quiz" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("一题失败得零分且 suspicious", func(t *testing.T) {
		got := SummarizeChecks([]Evaluation{passedBasicItem(), quizFailedItem("q1")}, false, "quick")
		if got.Score != 0 || !got.ScoreAvailable || !got.ScoreComplete || got.Level != "suspicious" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("两题一对一错得 50 且 uncertain", func(t *testing.T) {
		got := SummarizeChecks([]Evaluation{passedBasicItem(), quizPassedItem("q1"), quizFailedItem("q2")}, false, "quick")
		if got.Score != 50 || got.Level != "uncertain" || !got.ScoreComplete {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("三题错一得 67（半入取整）", func(t *testing.T) {
		got := SummarizeChecks([]Evaluation{
			passedBasicItem(),
			quizPassedItem("q1"), quizPassedItem("q2"), quizFailedItem("q3"),
		}, false, "quick")
		if got.Score != 67 || got.Level != "uncertain" || !got.ScoreComplete {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("三题对二半入得 67 而非 66.67 截断", func(t *testing.T) {
		// 2/3*100=66.67 → 67（半入取整）。
		got := SummarizeChecks([]Evaluation{
			passedBasicItem(),
			quizPassedItem("q1"), quizPassedItem("q2"), quizFailedItem("q3"),
		}, false, "quick")
		if got.Score != 67 {
			t.Fatalf("score=%d want=67", got.Score)
		}
	})
	t.Run("全部失败得零分", func(t *testing.T) {
		got := SummarizeChecks([]Evaluation{
			passedBasicItem(),
			quizFailedItem("q1"), quizFailedItem("q2"),
		}, false, "quick")
		if got.Score != 0 || got.Level != "suspicious" || !got.ScoreComplete {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("部分判定得分为已判定题百分比且不完整", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), quizPassedItem("q1"), quizRequestFailureItem("q2"), quizUnattemptedItem("q3")}
		got := SummarizeChecks(checks, false, "quick")
		if got.Score != 100 || !got.ScoreAvailable || got.ScoreComplete || got.Level != "uncertain" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("部分判定已判定部分低于阈值仍按分数定级", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), quizFailedItem("q1"), quizRequestFailureItem("q2")}
		got := SummarizeChecks(checks, false, "quick")
		if got.Score != 0 || got.Level != "suspicious" || got.ScoreComplete {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("题库不可用无分", func(t *testing.T) {
		got := SummarizeChecks([]Evaluation{passedBasicItem(), quizUnavailableItem()}, false, "quick")
		if got.ScoreAvailable || got.ScoreComplete || got.Score != 0 || got.MaxScore != 0 || got.ScoreBasis != "" || got.Level != "uncertain" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("超时处罚开启时题库超时终态按失败计入", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			quizPassedItem("q1"),
			{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"questionId": "q2", "requestFailure": true, "excludedFromScoring": true, "terminalFailure": true, "error": TimeoutPenaltyProbeError}},
		}
		got := SummarizeChecksWithTimeoutPenalty(checks, false, "quick", true)
		// q2 超时终态按失败计入 → judged=2、passed=1 → 50 分且题库完整判定。
		if got.Score != 50 || !got.ScoreAvailable || !got.ScoreComplete || got.Level != "uncertain" {
			t.Fatalf("timeout-penalized quiz must count as failed: %+v", got)
		}
		// 关闭开关时同一证据是未判定题：只判 q1（100 分）且题库不完整。
		off := SummarizeChecksWithTimeoutPenalty(checks, false, "quick", false)
		if off.Score != 100 || !off.ScoreAvailable || off.ScoreComplete {
			t.Fatalf("penalty off keeps the item unjudged: %+v", off)
		}
	})
	t.Run("trusted_comparison 前缀题库项不进入目标分", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), quizPassedItem("q1"), {Kind: "trusted_comparison.custom_quiz", Status: "failed", Evidence: map[string]any{"verdict": "fail"}}}
		got := SummarizeChecks(checks, true, "quick")
		// 对照侧题库失败不进目标分母：目标唯一已判定题通过 → 100 分。
		if got.Score != 100 || !got.ScoreAvailable || got.Level != "likely" {
			t.Fatalf("summary=%+v", got)
		}
	})
}

// ---- 等级阶梯与阈值边界 ----

func TestSummarizeChecksScoreLadderBoundaries(t *testing.T) {
	quickWithScore := func(score int) []Evaluation {
		checks := []Evaluation{passedBasicItem()}
		// 3 题等权构造 {0,33,67,100}，2 题构造 {0,50,100}。
		switch score {
		case 100:
			checks = append(checks, quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"))
		case 67:
			checks = append(checks, quizPassedItem("q1"), quizPassedItem("q2"), quizFailedItem("q3"))
		case 33:
			checks = append(checks, quizPassedItem("q1"), quizFailedItem("q2"), quizFailedItem("q3"))
		case 50:
			checks = append(checks, quizPassedItem("q1"), quizFailedItem("q2"))
		case 0:
			checks = append(checks, quizFailedItem("q1"), quizFailedItem("q2"))
		}
		return checks
	}
	if got := SummarizeChecks(quickWithScore(100), false, "quick"); got.Level != "likely" {
		t.Fatalf("quick 100 应为 likely 上限: %+v", got)
	}
	if got := SummarizeChecks(quickWithScore(67), false, "quick"); got.Level != "uncertain" {
		t.Fatalf("67 应为 uncertain: %+v", got)
	}
	if got := SummarizeChecks(quickWithScore(33), false, "quick"); got.Level != "suspicious" {
		t.Fatalf("33 应为 suspicious: %+v", got)
	}
	if got := SummarizeChecks(quickWithScore(0), false, "quick"); got.Level != "suspicious" {
		t.Fatalf("0 应为 suspicious: %+v", got)
	}
	// quick 不得给出 high_confidence，即使分数达标。
	fullReady := append(quickWithScore(100),
		Evaluation{Kind: "behavior_probe", Status: "passed", Evidence: map[string]any{"successCount": 8, "passedCount": 8}},
		Evaluation{Kind: "stability", Status: "passed", Evidence: map[string]any{"probeCount": 3}},
		Evaluation{Kind: "sampling_statistics", Status: "passed", Evidence: map[string]any{"reasonCodes": []string{}}},
	)
	if got := SummarizeChecks(fullReady, false, "quick"); got.Level == "high_confidence" {
		t.Fatalf("quick 不得达到 high_confidence: %+v", got)
	}
}

// TestSummarizeChecksScoreMatchesQuizAggregate 是非 PG 可执行的一致性对照：
// 运行级 summary 的分数/完整性必须等于独立计算的题库聚合结果，且等级严格
// 按题库分阶梯收敛（<50 suspicious；<78 或不完整 uncertain；其余 likely）。
// 该测试替代 owner 侧对自身同名聚合的镜像断言，验证真实调用链而非同义反复。
func TestSummarizeChecksScoreMatchesQuizAggregate(t *testing.T) {
	timeoutItem := Evaluation{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{
		"questionId": "q-timeout", "terminalFailure": true, "error": TimeoutPenaltyProbeError,
		"requestFailure": true, "excludedFromScoring": true, "evidenceInsufficient": true,
	}}
	cases := []struct {
		name           string
		quiz           []Evaluation
		timeoutPenalty bool
		wantLevel      string
	}{
		{"全部通过 100", []Evaluation{quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3")}, false, "likely"},
		{"两过一败 67", []Evaluation{quizPassedItem("q1"), quizPassedItem("q2"), quizFailedItem("q3")}, false, "uncertain"},
		{"一过两败 33", []Evaluation{quizPassedItem("q1"), quizFailedItem("q2"), quizFailedItem("q3")}, false, "suspicious"},
		{"请求失败未判定不完整", []Evaluation{quizPassedItem("q1"), quizRequestFailureItem("q2")}, false, "uncertain"},
		{"题库不可用无分", []Evaluation{quizUnavailableItem()}, false, "uncertain"},
		{"超时按失败计入 50", []Evaluation{quizPassedItem("q1"), timeoutItem}, true, "uncertain"},
		{"超时关闭不完整", []Evaluation{quizPassedItem("q1"), timeoutItem}, false, "uncertain"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			aggregate := AggregateQuizWithConfigured(testCase.quiz, testCase.timeoutPenalty, 0)
			checks := append([]Evaluation{passedBasicItem()}, testCase.quiz...)
			summary := SummarizeChecksWithTimeoutPenalty(checks, false, "quick", testCase.timeoutPenalty)
			if summary.Score != aggregate.Score || summary.ScoreAvailable != aggregate.ScoreAvailable || summary.ScoreComplete != aggregate.ScoreComplete {
				t.Fatalf("summary score=%d available=%v complete=%v, aggregate=%+v", summary.Score, summary.ScoreAvailable, summary.ScoreComplete, aggregate)
			}
			if aggregate.ScoreAvailable {
				if summary.MaxScore != 100 || summary.ScoreBasis != "custom_quiz" {
					t.Fatalf("有分时必须 MaxScore=100/ScoreBasis=custom_quiz: %+v", summary)
				}
			} else if summary.MaxScore != 0 || summary.ScoreBasis != "" {
				t.Fatalf("无分时必须 MaxScore=0/ScoreBasis 为空: %+v", summary)
			}
			if summary.Level != testCase.wantLevel {
				t.Fatalf("level=%q want %q, summary=%+v", summary.Level, testCase.wantLevel, summary)
			}
		})
	}
	// owner 传入冻结配置题数时，summary 与题库聚合使用同一分母：题项少于配置
	// 数时不得判完整，等级必须封顶 uncertain（修复 owner/summary 双分母）。
	t.Run("冻结配置题数大于已产题项", func(t *testing.T) {
		quiz := []Evaluation{quizPassedItem("q1")}
		checks := append([]Evaluation{passedBasicItem()}, quiz...)
		summary := SummarizeChecksWithQuizConfigured(checks, false, "quick", false, 3)
		aggregate := AggregateQuizWithConfigured(quiz, false, 3)
		if summary.Score != aggregate.Score || summary.ScoreAvailable != aggregate.ScoreAvailable || summary.ScoreComplete != aggregate.ScoreComplete {
			t.Fatalf("summary score=%d available=%v complete=%v, aggregate=%+v", summary.Score, summary.ScoreAvailable, summary.ScoreComplete, aggregate)
		}
		if summary.ScoreAvailable != true || summary.ScoreComplete != false || summary.Score != 100 || summary.Level != "uncertain" {
			t.Fatalf("explicit configured mismatch must stay incomplete/uncertain: %+v", summary)
		}
	})
}

// ---- 核心传输不可用 / 基础内容门 / protocol_stream 分类 ----

func TestSummarizeChecksCoreTransportUnavailable(t *testing.T) {
	t.Run("basic skipped + requestFailure", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "skipped", Evidence: terminalCoreEvidence()},
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "unavailable" || got.Message != "目标模型链路不可检测或上游不可用" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("SSE stream skipped 终止整轮", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			{Kind: "responses_stream", Status: "skipped", Evidence: terminalCoreEvidence()},
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "unavailable" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("题库请求失败不触发核心不可用", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), quizRequestFailureItem("q1")}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level == "unavailable" {
			t.Fatalf("quiz request failure is not a core transport failure: %+v", got)
		}
	})
}

func TestSummarizeChecksBasicContentGateFailsUnavailable(t *testing.T) {
	t.Run("完整 200 failed 无 mismatch", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "failed", Evidence: map[string]any{"success": true, "modelMismatch": false, "responseModel": "", "outputMatches": false}},
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "unavailable" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("完整 200 warning（模型匹配但输出不符）", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "warning", Evidence: map[string]any{"success": true, "modelMismatch": false, "matchedModel": true, "responseModel": "gpt-5.6-sol", "outputMatches": false}},
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "unavailable" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("完整 200 warning（模型缺失但输出匹配）", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "warning", Evidence: map[string]any{"success": true, "modelMismatch": false, "matchedModel": false, "responseModel": "", "outputMatches": true}},
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "unavailable" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("基础门失败时题库分不改变 unavailable", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "warning", Evidence: map[string]any{"success": true}},
			quizPassedItem("q1"),
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "unavailable" {
			t.Fatalf("summary=%+v", got)
		}
	})
}

func TestSummarizeChecksProtocolStreamContentFailureCapsUncertain(t *testing.T) {
	t.Run("完整 200 内容失败仅辅助 failed", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			{Kind: "protocol_stream", Status: "failed", Evidence: map[string]any{"success": true, "modelMismatch": false, "responseModel": "gpt-5.6-sol", "matchedModel": true, "outputMatches": false}},
			quizPassedItem("q1"),
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "uncertain" {
			t.Fatalf("stream content failure must cap at uncertain: %+v", got)
		}
		if got.TimeoutCoreUnavailableException {
			t.Fatalf("stream content failure must not set the timeout exception: %+v", got)
		}
	})
	t.Run("stream warning 同样封顶", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			{Kind: "protocol_stream", Status: "warning", Evidence: map[string]any{"success": true, "modelMismatch": false}},
			quizPassedItem("q1"),
		}
		if got := SummarizeChecks(checks, false, "quick"); got.Level != "uncertain" {
			t.Fatalf("summary=%+v", got)
		}
	})
}

// ---- 硬异常分层 ----

func TestSummarizeChecksHardAnomalySources(t *testing.T) {
	t.Run("目标侧 modelMismatch + responseModel + success 短路 suspicious", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "failed", Evidence: map[string]any{"success": true, "modelMismatch": true, "responseModel": "gpt-6-luna", "expectedModel": "gpt-5.6-sol"}},
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "suspicious" || !got.HardAnomaly {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("mappingStatus=configured_mapping 的第三模型仅等级 suspicious", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "failed", Evidence: map[string]any{"success": true, "modelMismatch": true, "responseModel": "gpt-6-luna", "modelMappingApplied": true, "requestModel": "gpt-5.6-public"}},
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "suspicious" || !got.HardAnomaly {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("identity_extraction context_tampering 短路", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "identity_extraction", Status: "failed", Evidence: map[string]any{"reasonCode": "context_tampering", "contextTampering": true, "tamperedClaim": "gpt-6-luna"}},
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "suspicious" || !got.HardAnomaly {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("sampling mixing_detected / systematic_divergence 短路", func(t *testing.T) {
		for _, code := range []string{"mixing_detected", "systematic_divergence"} {
			checks := []Evaluation{
				passedBasicItem(),
				Evaluation{Kind: "sampling_statistics", Status: "failed", Evidence: map[string]any{"reasonCodes": []string{code}}},
			}
			if got := SummarizeChecks(checks, false, "full"); got.Level != "suspicious" || !got.HardAnomaly {
				t.Fatalf("%s 必须整轮 suspicious: %+v", code, got)
			}
		}
	})
	t.Run("注入警告与无短路码不触发硬异常", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "identity_extraction", Status: "warning", Evidence: map[string]any{"reasonCode": "injected_instructions_detected"}},
		}
		if got := SummarizeChecks(checks, false, "quick"); got.HardAnomaly {
			t.Fatalf("injection warning must not short-circuit: %+v", got)
		}
	})
	t.Run("对照账户证据不进入目标硬异常", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "trusted_comparison.identity_extraction", Status: "failed", Evidence: map[string]any{"reasonCode": "context_tampering", "contextTampering": true}},
			Evaluation{Kind: "trusted_comparison.protocol_basic", Status: "failed", Evidence: map[string]any{"success": true, "modelMismatch": true, "responseModel": "gpt-6-luna"}},
		}
		got := SummarizeChecks(checks, true, "full")
		if got.HardAnomaly || got.Level == "suspicious" {
			t.Fatalf("trusted_comparison evidence must not trigger target hard anomaly: %+v", got)
		}
	})
	t.Run("核心传输不可用时硬异常不提升等级", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "skipped", Evidence: terminalCoreEvidence()},
			Evaluation{Kind: "identity_extraction", Status: "failed", Evidence: map[string]any{"reasonCode": "context_tampering", "contextTampering": true}},
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "unavailable" || got.HardAnomaly {
			t.Fatalf("core transport unavailable wins: %+v", got)
		}
	})
	t.Run("无 responseModel 的聚合证据不触发模型冲突硬异常", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "behavior_probe", Status: "failed", Evidence: map[string]any{"modelMismatch": true}},
		}
		if got := SummarizeChecks(checks, false, "full"); got.HardAnomaly {
			t.Fatalf("aggregate evidence without top-level responseModel must not trigger: %+v", got)
		}
	})
}

// ---- 必需辅助家族与 high_confidence ----

func quickRequiredPassed(checks []Evaluation) []Evaluation {
	base := []Evaluation{passedBasicItem()}
	base = append(base, checks...)
	return base
}

func TestSummarizeChecksRequiredAuxiliaryFamilies(t *testing.T) {
	fullQuizFull := []Evaluation{
		passedBasicItem(),
		Evaluation{Kind: "usage_shape", Status: "passed", Evidence: map[string]any{"success": true, "usage": map[string]any{"total_tokens": 2}}},
		Evaluation{Kind: "identity_selfreport", Status: "passed", Evidence: map[string]any{"consistent": true}},
		Evaluation{Kind: "identity_extraction", Status: "passed", Evidence: map[string]any{"clean": true}},
		Evaluation{Kind: "identity_anchor", Status: "passed", Evidence: map[string]any{"answerMatches": true}},
		quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
	}
	t.Run("quick 缺身份族不封顶（未产生不算缺失）", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3")}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "likely" {
			t.Fatalf("missing identity items are not required when absent: %+v", got)
		}
	})
	t.Run("quick 身份族 warning 封顶 uncertain", func(t *testing.T) {
		checks := quickRequiredPassed([]Evaluation{
			Evaluation{Kind: "identity_selfreport", Status: "warning", Evidence: map[string]any{}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		})
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "uncertain" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("full behavior skipped 封顶 uncertain（证据门移除后只影响等级）", func(t *testing.T) {
		checks := append(append([]Evaluation(nil), fullQuizFull...),
			Evaluation{Kind: "behavior_probe", Status: "skipped", Evidence: map[string]any{"requestFailure": true, "excludedFromScoring": true}},
		)
		got := SummarizeChecks(checks, false, "full")
		if got.Level != "uncertain" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("full 无可信对比上限 likely", func(t *testing.T) {
		checks := append(append([]Evaluation(nil), fullQuizFull...),
			Evaluation{Kind: "behavior_probe", Status: "passed", Evidence: map[string]any{"successCount": 8, "passedCount": 8}},
			Evaluation{Kind: "stability", Status: "passed", Evidence: map[string]any{"probeCount": 3}},
			Evaluation{Kind: "sampling_statistics", Status: "passed", Evidence: map[string]any{"reasonCodes": []string{}}},
			Evaluation{Kind: "distribution", Status: "skipped", Evidence: map[string]any{"evidenceInsufficient": true, "excludedFromScoring": true, "reason": "trusted_comparison_not_attached"}},
		)
		got := SummarizeChecks(checks, false, "full")
		if got.Level != "likely" {
			t.Fatalf("full without trusted comparison caps at likely: %+v", got)
		}
	})
	t.Run("full + 可信对比通过 + 全必需通过 → high_confidence", func(t *testing.T) {
		checks := append(append([]Evaluation(nil), fullQuizFull...),
			Evaluation{Kind: "behavior_probe", Status: "passed", Evidence: map[string]any{"successCount": 8, "passedCount": 8}},
			Evaluation{Kind: "stability", Status: "passed", Evidence: map[string]any{"probeCount": 3}},
			Evaluation{Kind: "sampling_statistics", Status: "passed", Evidence: map[string]any{"reasonCodes": []string{}}},
			Evaluation{Kind: "distribution_similarity", Status: "passed", Evidence: map[string]any{"pairCount": 5}},
			Evaluation{Kind: "comparison", Status: "passed", Evidence: map[string]any{"matchedModel": true}},
		)
		got := SummarizeChecks(checks, true, "full")
		if got.Level != "high_confidence" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("full + 可信对比 comparison skipped → 封顶", func(t *testing.T) {
		checks := append(append([]Evaluation(nil), fullQuizFull...),
			Evaluation{Kind: "behavior_probe", Status: "passed", Evidence: map[string]any{"successCount": 8, "passedCount": 8}},
			Evaluation{Kind: "stability", Status: "passed", Evidence: map[string]any{"probeCount": 3}},
			Evaluation{Kind: "sampling_statistics", Status: "passed", Evidence: map[string]any{"reasonCodes": []string{}}},
			Evaluation{Kind: "distribution_similarity", Status: "passed", Evidence: map[string]any{"pairCount": 5}},
			Evaluation{Kind: "comparison", Status: "skipped", Evidence: map[string]any{"requestFailure": true, "excludedFromScoring": true}},
		)
		got := SummarizeChecks(checks, true, "full")
		if got.Level == "high_confidence" {
			t.Fatalf("skipped comparison must cap: %+v", got)
		}
	})
	t.Run("quick + 可信对比聚合通过 → likely", func(t *testing.T) {
		checks := quickRequiredPassed([]Evaluation{
			Evaluation{Kind: "trusted_comparison.comparison", Status: "passed", Evidence: map[string]any{"targetBasicSuccess": true, "comparisonBasicSuccess": true}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		})
		got := SummarizeChecks(checks, true, "quick")
		if got.Level != "likely" {
			t.Fatalf("quick 可信对比聚合通过不得封顶: %+v", got)
		}
	})
	t.Run("quick + 可信对比聚合 failed → uncertain", func(t *testing.T) {
		checks := quickRequiredPassed([]Evaluation{
			Evaluation{Kind: "trusted_comparison.comparison", Status: "failed", Evidence: map[string]any{"comparisonBasicModelMismatch": true}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		})
		got := SummarizeChecks(checks, true, "quick")
		if got.Level != "uncertain" {
			t.Fatalf("quick 可信对比聚合 failed 必须封顶: %+v", got)
		}
	})
	t.Run("quick + 可信对比聚合 warning → uncertain", func(t *testing.T) {
		checks := quickRequiredPassed([]Evaluation{
			Evaluation{Kind: "trusted_comparison.comparison", Status: "warning", Evidence: map[string]any{"comparisonBasicSuccess": true}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		})
		got := SummarizeChecks(checks, true, "quick")
		if got.Level != "uncertain" {
			t.Fatalf("quick 可信对比聚合 warning 必须封顶: %+v", got)
		}
	})
	t.Run("quick + 可信对比聚合 skipped（请求失败）→ uncertain", func(t *testing.T) {
		checks := quickRequiredPassed([]Evaluation{
			Evaluation{Kind: "trusted_comparison.comparison", Status: "skipped", Evidence: map[string]any{"requestFailure": true, "excludedFromScoring": true}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		})
		got := SummarizeChecks(checks, true, "quick")
		if got.Level != "uncertain" {
			t.Fatalf("quick 可信对比聚合 skipped 必须封顶: %+v", got)
		}
	})
	t.Run("quick 对照账户嵌套项异常不封顶目标等级", func(t *testing.T) {
		checks := quickRequiredPassed([]Evaluation{
			Evaluation{Kind: "trusted_comparison.comparison", Status: "passed", Evidence: map[string]any{"targetBasicSuccess": true, "comparisonBasicSuccess": true}},
			Evaluation{Kind: "trusted_comparison.identity_selfreport", Status: "warning", Evidence: map[string]any{"consistent": false}},
			Evaluation{Kind: "trusted_comparison.usage_shape", Status: "skipped", Evidence: map[string]any{"requestFailure": true, "excludedFromScoring": true}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		})
		got := SummarizeChecks(checks, true, "quick")
		if got.Level != "likely" {
			t.Fatalf("对照账户嵌套项不得作为目标必需家族: %+v", got)
		}
	})
	t.Run("未启用可信对比时缺少 cross_model/distribution 不降低等级", func(t *testing.T) {
		checks := append(append([]Evaluation(nil), fullQuizFull...),
			Evaluation{Kind: "behavior_probe", Status: "passed", Evidence: map[string]any{"successCount": 8, "passedCount": 8}},
			Evaluation{Kind: "stability", Status: "passed", Evidence: map[string]any{"probeCount": 3}},
			Evaluation{Kind: "sampling_statistics", Status: "passed", Evidence: map[string]any{"reasonCodes": []string{}}},
		)
		got := SummarizeChecks(checks, false, "full")
		if got.Level != "likely" {
			t.Fatalf("disabled comparison must not cap: %+v", got)
		}
	})
	t.Run("SSE 模式 protocol_stream 必需且不通过封顶", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "responses_stream", Status: "warning", Evidence: map[string]any{"success": true}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "uncertain" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("score<50 时辅助封顶不抬高 suspicious", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), quizFailedItem("q1"), quizFailedItem("q2")}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "suspicious" {
			t.Fatalf("summary=%+v", got)
		}
	})
}

// ---- modelCheckUnverified 推导与超时豁免 ----

func TestSummarizeChecksModelCheckUnverified(t *testing.T) {
	t.Run("非超时辅助 terminal 置 unverified 封顶", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "behavior_probe", Status: "skipped", Evidence: terminalCoreEvidence()},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecks(checks, false, "quick")
		if got.Level != "uncertain" {
			t.Fatalf("terminal evidence must cap at uncertain: %+v", got)
		}
	})
	t.Run("辅助超时 terminal 开关开启仍置 unverified", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "usage_shape", Status: "skipped", Evidence: map[string]any{"requestFailure": true, "terminalFailure": true, "error": TimeoutPenaltyProbeError}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecksWithTimeoutPenalty(checks, false, "quick", true)
		if got.Level != "uncertain" {
			t.Fatalf("aux timeout stays unverified: %+v", got)
		}
	})
	t.Run("核心协议超时 terminal 开关开启被豁免不封顶", func(t *testing.T) {
		// 核心超时终态本身即核心传输不可用 → unavailable；豁免体现在
		// 不被 unverified 抑制与 TimeoutCoreUnavailableException=true。
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "skipped", Evidence: timeoutCoreEvidence()},
		}
		got := SummarizeChecksWithTimeoutPenalty(checks, false, "quick", true)
		if got.Level != "unavailable" || !got.TimeoutCoreUnavailableException {
			t.Fatalf("core timeout exception must be recorded: %+v", got)
		}
	})
	t.Run("题库超时终态题开关开启被豁免", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"questionId": "q1", "requestFailure": true, "excludedFromScoring": true, "terminalFailure": true, "error": TimeoutPenaltyProbeError}},
			quizPassedItem("q2"),
		}
		got := SummarizeChecksWithTimeoutPenalty(checks, false, "quick", true)
		if got.Score != 50 || got.Level != "uncertain" {
			t.Fatalf("quiz timeout exemption keeps the scored ladder: %+v", got)
		}
	})
	t.Run("非超时核心终态仍判 unavailable", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "skipped", Evidence: terminalCoreEvidence()},
		}
		got := SummarizeChecksWithTimeoutPenalty(checks, false, "quick", true)
		if got.Level != "unavailable" || got.TimeoutCoreUnavailableException {
			t.Fatalf("non-timeout terminal must not set the exception: %+v", got)
		}
	})
}

// ---- 超时处罚谓词 ----

func TestIsTimeoutPenaltyEvidence(t *testing.T) {
	evidence := timeoutCoreEvidence()
	if !IsTimeoutPenaltyEvidence("custom_quiz", evidence) {
		t.Fatal("terminalFailure + 超时 error 必须判为超时证据")
	}
	if IsTimeoutPenaltyEvidence("custom_quiz", map[string]any{"terminalFailure": true}) {
		t.Fatal("缺少超时 error 不得判为超时证据")
	}
	if IsTimeoutPenaltyEvidence("custom_quiz", map[string]any{"error": TimeoutPenaltyProbeError}) {
		t.Fatal("缺少 terminalFailure 不得判为超时证据")
	}
	if IsTimeoutPenaltyEvidence("trusted_comparison.protocol_basic", evidence) {
		t.Fatal("trusted_comparison 前缀环节必须排除")
	}
	if IsTimeoutPenaltyEvidence("protocol_basic", map[string]any{"terminalFailure": true, "error": "J3b probe canceled"}) {
		t.Fatal("非超时错误原文不得判为超时证据")
	}
}

func TestIsCoreProtocolTimeoutPenaltyEvidence(t *testing.T) {
	evidence := timeoutCoreEvidence()
	for _, kind := range []string{"protocol_basic", "protocol_stream", "responses_stream", "trusted_side.protocol_basic"} {
		if !IsCoreProtocolTimeoutPenaltyEvidence(kind, evidence) {
			t.Fatalf("核心协议超时终态必须命中窄谓词 kind=%q", kind)
		}
	}
	for _, kind := range []string{"custom_quiz", "usage_shape", "identity_anchor", "behavior_probe", "stability", "sampling_statistics", "unknown_future_family"} {
		if IsCoreProtocolTimeoutPenaltyEvidence(kind, evidence) {
			t.Fatalf("题库/辅助/未知 kind 不得命中窄谓词 kind=%q", kind)
		}
	}
	if IsCoreProtocolTimeoutPenaltyEvidence("trusted_comparison.protocol_basic", evidence) {
		t.Fatal("trusted_comparison 前缀必须排除（含 scoped 形式）")
	}
	if IsCoreProtocolTimeoutPenaltyEvidence("protocol_basic", map[string]any{"terminalFailure": true}) {
		t.Fatal("缺少超时 error 不得命中")
	}
	if IsCoreProtocolTimeoutPenaltyEvidence("protocol_basic", map[string]any{"error": TimeoutPenaltyProbeError}) {
		t.Fatal("缺少 terminalFailure 不得命中")
	}
	if IsCoreProtocolTimeoutPenaltyEvidence("protocol_basic", map[string]any{"terminalFailure": true, "error": "J3b upstream response read failed"}) {
		t.Fatal("非超时错误不得命中")
	}
}

// SummarizeChecks 必须与 timeoutPenalty=false 的扩展版本逐字段等价。
func TestSummarizeChecksEquivalentToTimeoutPenaltyOff(t *testing.T) {
	checks := []Evaluation{
		passedBasicItem(),
		Evaluation{Kind: "identity_selfreport", Status: "passed", Evidence: map[string]any{"consistent": true}},
		quizPassedItem("q1"), quizFailedItem("q2"),
	}
	a := SummarizeChecks(checks, false, "quick")
	b := SummarizeChecksWithTimeoutPenalty(checks, false, "quick", false)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("SummarizeChecks must equal timeoutPenalty=false: %+v vs %+v", a, b)
	}
}
