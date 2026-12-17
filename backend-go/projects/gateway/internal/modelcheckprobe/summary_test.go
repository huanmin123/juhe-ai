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

func passedStreamItem() Evaluation {
	return Evaluation{Kind: "protocol_stream", Status: "passed", Evidence: map[string]any{"success": true, "matchedModel": true, "modelMismatch": false, "responseModel": "gpt-5.6-sol", "expectedModel": "gpt-5.6-sol", "outputMatches": true}}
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

// ---- 综合质量分公式（AC-01：score = max(0, 题库分 − aux_deduction)） ----

func TestSummarizeChecksCompositeScoreFormula(t *testing.T) {
	t.Run("无题库无分固定 uncertain", func(t *testing.T) {
		got := SummarizeChecksWithQuizConfigured([]Evaluation{passedBasicItem(), passedStreamItem()}, 0)
		if got.Level != "uncertain" || got.ScoreAvailable || got.ScoreComplete || got.Score != 0 || got.MaxScore != 0 || got.ScoreBasis != "" {
			t.Fatalf("summary=%+v", got)
		}
		if got.QuizScore != 0 || got.AuxDeduction != 0 {
			t.Fatalf("无分时 quizScore/auxDeduction 必须为零值: %+v", got)
		}
		// 在场计分项仍产出 0 扣分明细行（owner 投影用），passed 不封顶。
		if len(got.AuxiliaryItems) != 1 || got.AuxiliaryItems[0].Kind != "protocol_stream" || got.AuxiliaryItems[0].Deducted != 0 {
			t.Fatalf("无分时在场计分项明细=%+v", got.AuxiliaryItems)
		}
	})
	t.Run("题库满分且辅助全通过得 100", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), passedStreamItem(),
			Evaluation{Kind: "identity_selfreport", Status: "passed", Evidence: map[string]any{"consistent": true}},
			Evaluation{Kind: "identity_extraction", Status: "passed", Evidence: map[string]any{"clean": true}},
			Evaluation{Kind: "identity_anchor", Status: "passed", Evidence: map[string]any{"answerMatches": true}},
			Evaluation{Kind: "behavior_probe", Status: "passed", Evidence: map[string]any{"successCount": 4, "passedCount": 4}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Score != 100 || got.MaxScore != 100 || !got.ScoreAvailable || !got.ScoreComplete || got.ScoreBasis != "composite" {
			t.Fatalf("summary=%+v", got)
		}
		if got.QuizScore != 100 || got.AuxDeduction != 0 {
			t.Fatalf("quizScore=%d auxDeduction=%d", got.QuizScore, got.AuxDeduction)
		}
	})
	t.Run("题库满分加辅助扣分取差值", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), passedStreamItem(),
			Evaluation{Kind: "identity_selfreport", Status: "failed", Evidence: map[string]any{"reasonCode": "identity_selfreport_inconsistent"}},
			Evaluation{Kind: "behavior_probe", Status: "warning", Evidence: map[string]any{"successCount": 4, "passedCount": 3}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		// 题库 100 − 自报 failed 4 − 行为 warning 2 = 94；≥78 且完整 → likely（S2）。
		if got.Score != 94 || got.QuizScore != 100 || got.AuxDeduction != 6 || got.Level != "likely" {
			t.Fatalf("score=%d quiz=%d aux=%d level=%s", got.Score, got.QuizScore, got.AuxDeduction, got.Level)
		}
		for _, item := range checks {
			kind := unscopedKind(item.Kind)
			if auxiliaryScoringKind(kind) {
				if item.Evidence["deductionWeight"] != auxiliaryScoringWeight {
					t.Fatalf("%s 缺 deductionWeight: %+v", kind, item.Evidence)
				}
			}
		}
		selfreport := checks[2].Evidence
		if selfreport["deducted"] != 4 {
			t.Fatalf("自报 failed 应扣 4: %+v", selfreport)
		}
		behavior := checks[3].Evidence
		if behavior["deducted"] != 2 {
			t.Fatalf("行为 warning 应扣 2: %+v", behavior)
		}
	})
	t.Run("扣分明细与 AuxiliaryItems 同源", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), passedStreamItem(),
			Evaluation{Kind: "identity_selfreport", Status: "failed", Evidence: map[string]any{"reasonCode": "identity_selfreport_inconsistent"}},
			Evaluation{Kind: "identity_extraction", Status: "failed", Evidence: map[string]any{"reasonCode": "identity_injected"}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		// 锚点与行为未产生（不适用不算缺失、不扣分）：在场计分项全部产出
		// 明细行（含 passed 的 0 扣分行），按 kind 排序。
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.AuxDeduction != 8 || len(got.AuxiliaryItems) != 3 {
			t.Fatalf("aux=%d items=%+v", got.AuxDeduction, got.AuxiliaryItems)
		}
		want := []AuxiliaryItem{
			{Kind: "identity_extraction", Status: "failed", Weight: 4, Deducted: 4},
			{Kind: "identity_selfreport", Status: "failed", Weight: 4, Deducted: 4},
			{Kind: "protocol_stream", Status: "passed", Weight: 4, Deducted: 0},
		}
		if !reflect.DeepEqual(got.AuxiliaryItems, want) {
			t.Fatalf("items=%+v want=%+v", got.AuxiliaryItems, want)
		}
	})
	t.Run("扣分下限为 0", func(t *testing.T) {
		// 题库 0 分 + 扣 8 → score = max(0, −8) = 0，suspicious。
		checks := []Evaluation{passedBasicItem(), passedStreamItem(),
			Evaluation{Kind: "identity_selfreport", Status: "failed", Evidence: map[string]any{}},
			quizFailedItem("q1"), quizFailedItem("q2"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Score != 0 || got.QuizScore != 0 || got.AuxDeduction != 4 || got.Level != "suspicious" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("扣分合计封顶 20", func(t *testing.T) {
		// 理论合计 = 5 个在场计分项 × 4 = 20，正好等于上限；封顶不变量成立。
		// 流式项用内容失败（无 requestFailure），核心门不受影响。
		checks := []Evaluation{passedBasicItem(),
			Evaluation{Kind: "protocol_stream", Status: "failed", Evidence: map[string]any{"success": true, "outputMatches": false, "responseModel": "m", "matchedModel": true}},
			Evaluation{Kind: "identity_selfreport", Status: "failed", Evidence: map[string]any{}},
			Evaluation{Kind: "identity_extraction", Status: "failed", Evidence: map[string]any{}},
			Evaluation{Kind: "identity_anchor", Status: "failed", Evidence: map[string]any{}},
			Evaluation{Kind: "behavior_probe", Status: "failed", Evidence: map[string]any{}},
			quizFailedItem("q1"), quizFailedItem("q2"), quizFailedItem("q3"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.AuxDeduction != 20 {
			t.Fatalf("auxDeduction=%d want 20", got.AuxDeduction)
		}
		// 0 − 20 → 0 分 suspicious（score<50）。
		if got.Score != 0 || got.Level != "suspicious" {
			t.Fatalf("summary=%+v", got)
		}
	})
}

// ---- 状态到扣分/等级映射（AC-02/AC-03） ----

func TestSummarizeChecksAuxiliaryStateMapping(t *testing.T) {
	t.Run("其余状态不扣分并封顶 uncertain", func(t *testing.T) {
		// protocol_stream 的 skipped 必然伴随核心传输不可用（判定①），其封顶
		// 场景由 TestSummarizeChecksCoreTransportUnavailable 覆盖；此处只覆盖
		// 非核心计分项的「其余」状态。
		for _, testCase := range []struct {
			name string
			kind string
			item Evaluation
		}{
			{"自报 partial", "identity_selfreport", Evaluation{Kind: "identity_selfreport", Status: "failed", Evidence: map[string]any{"partial": true, "requestCount": 2}}},
			{"锚点请求失败", "identity_anchor", Evaluation{Kind: "identity_anchor", Status: "skipped", Evidence: map[string]any{"requestFailure": true, "excludedFromScoring": true, "evidenceInsufficient": true}}},
			{"行为族终态失败", "behavior_probe", Evaluation{Kind: "behavior_probe", Status: "warning", Evidence: map[string]any{"terminalFailure": true, "requestFailure": true, "evidenceInsufficient": true, "excludedFromScoring": true}}},
		} {
			t.Run(testCase.name, func(t *testing.T) {
				checks := []Evaluation{passedBasicItem(), testCase.item, quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3")}
				got := SummarizeChecksWithQuizConfigured(checks, 0)
				if got.Level != "uncertain" {
					t.Fatalf("「其余」状态必须封顶 uncertain: %+v", got)
				}
				if got.AuxDeduction != 0 {
					t.Fatalf("「其余」状态不得扣分: %+v", got)
				}
			})
		}
	})
	t.Run("responses_stream 与 protocol_stream 同权扣分", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(),
			Evaluation{Kind: "responses_stream", Status: "failed", Evidence: map[string]any{"success": true, "modelMismatch": false, "responseModel": "gpt-5.6-sol", "matchedModel": true, "outputMatches": false}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		// AC-05R：responses_stream failed 扣满权重 4；100−4=96 ≥78 → likely。
		if got.AuxDeduction != 4 || got.Score != 96 || got.Level != "likely" {
			t.Fatalf("responses_stream 必须同权扣分: aux=%d score=%d level=%s", got.AuxDeduction, got.Score, got.Level)
		}
		if len(got.AuxiliaryItems) != 1 || got.AuxiliaryItems[0].Kind != "responses_stream" || got.AuxiliaryItems[0].Deducted != 4 {
			t.Fatalf("items=%+v", got.AuxiliaryItems)
		}
	})
	t.Run("流式探针内容失败改为扣分不再封顶", func(t *testing.T) {
		// 设计 §4.3 相对现状变化②：证据已形成的辅助 failed/warning 不再封顶
		// uncertain，改为进入扣分。
		checks := []Evaluation{passedBasicItem(),
			{Kind: "protocol_stream", Status: "failed", Evidence: map[string]any{"success": true, "modelMismatch": false, "responseModel": "gpt-5.6-sol", "matchedModel": true, "outputMatches": false}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.AuxDeduction != 4 || got.Score != 96 || got.Level != "likely" {
			t.Fatalf("stream 内容失败应扣 4 并保持 likely: %+v", got)
		}
	})
	t.Run("terminal 辅助证据置 modelCheckUnverified", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), passedStreamItem(),
			Evaluation{Kind: "behavior_probe", Status: "skipped", Evidence: terminalCoreEvidence()},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if !got.ModelCheckUnverified || got.Level != "uncertain" {
			t.Fatalf("terminal 证据必须置 unverified 并封顶: %+v", got)
		}
	})
}

// ---- 等级七步阶梯与阈值边界（AC-04） ----

func TestSummarizeChecksScoreLadderBoundaries(t *testing.T) {
	quizWithScore := func(score int) []Evaluation {
		checks := []Evaluation{passedBasicItem(), passedStreamItem()}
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
	if got := SummarizeChecksWithQuizConfigured(quizWithScore(100), 0); got.Level != "likely" {
		t.Fatalf("100 分且完整应为 likely 上限: %+v", got)
	}
	if got := SummarizeChecksWithQuizConfigured(quizWithScore(67), 0); got.Level != "uncertain" {
		t.Fatalf("67（<78）应为 uncertain: %+v", got)
	}
	if got := SummarizeChecksWithQuizConfigured(quizWithScore(33), 0); got.Level != "suspicious" {
		t.Fatalf("33 应为 suspicious: %+v", got)
	}
	if got := SummarizeChecksWithQuizConfigured(quizWithScore(0), 0); got.Level != "suspicious" {
		t.Fatalf("0 应为 suspicious: %+v", got)
	}
	t.Run("50 分边界保持 uncertain", func(t *testing.T) {
		got := SummarizeChecksWithQuizConfigured(quizWithScore(50), 0)
		if got.Score != 50 || got.Level != "uncertain" {
			t.Fatalf("50 分边界应 uncertain: %+v", got)
		}
	})
	t.Run("新运行不产生 high_confidence", func(t *testing.T) {
		checks := append(quizWithScore(100),
			Evaluation{Kind: "identity_selfreport", Status: "passed", Evidence: map[string]any{"consistent": true}},
			Evaluation{Kind: "identity_extraction", Status: "passed", Evidence: map[string]any{"clean": true}},
			Evaluation{Kind: "identity_anchor", Status: "passed", Evidence: map[string]any{"answerMatches": true}},
			Evaluation{Kind: "behavior_probe", Status: "passed", Evidence: map[string]any{"successCount": 4, "passedCount": 4}},
		)
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level == "high_confidence" {
			t.Fatalf("high_confidence 不得再产生: %+v", got)
		}
		if got.Level != "likely" {
			t.Fatalf("全通过上限是 likely: %+v", got)
		}
	})
}

// TestSummarizeChecksScoreMatchesQuizAggregate 是非 PG 可执行的一致性对照：
// 运行级 summary 的分数/完整性必须等于独立计算的题库聚合结果，QuizScore 与
// 题库分同源，ScoreBasis 恒 composite（有分时）。
func TestSummarizeChecksScoreMatchesQuizAggregate(t *testing.T) {
	cases := []struct {
		name      string
		quiz      []Evaluation
		wantLevel string
	}{
		{"全部通过 100", []Evaluation{quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3")}, "likely"},
		{"两过一败 67", []Evaluation{quizPassedItem("q1"), quizPassedItem("q2"), quizFailedItem("q3")}, "uncertain"},
		{"一过两败 33", []Evaluation{quizPassedItem("q1"), quizFailedItem("q2"), quizFailedItem("q3")}, "suspicious"},
		{"请求失败未判定不完整", []Evaluation{quizPassedItem("q1"), quizRequestFailureItem("q2")}, "uncertain"},
		{"题库不可用无分", []Evaluation{quizUnavailableItem()}, "uncertain"},
		{"超时终态不入分母", []Evaluation{quizPassedItem("q1"), quizRequestFailureItem("q2")}, "uncertain"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			aggregate := AggregateQuizWithConfigured(testCase.quiz, 0)
			checks := append([]Evaluation{passedBasicItem(), passedStreamItem()}, testCase.quiz...)
			summary := SummarizeChecksWithQuizConfigured(checks, 0)
			if summary.ScoreAvailable != aggregate.ScoreAvailable || summary.ScoreComplete != aggregate.ScoreComplete {
				t.Fatalf("summary available=%v complete=%v, aggregate=%+v", summary.ScoreAvailable, summary.ScoreComplete, aggregate)
			}
			if aggregate.ScoreAvailable {
				if summary.QuizScore != aggregate.Score {
					t.Fatalf("quizScore=%d, aggregate=%d", summary.QuizScore, aggregate.Score)
				}
				if summary.MaxScore != 100 || summary.ScoreBasis != "composite" {
					t.Fatalf("有分时必须 MaxScore=100/ScoreBasis=composite: %+v", summary)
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
		checks := append([]Evaluation{passedBasicItem(), passedStreamItem()}, quiz...)
		summary := SummarizeChecksWithQuizConfigured(checks, 3)
		aggregate := AggregateQuizWithConfigured(quiz, 3)
		if summary.ScoreAvailable != aggregate.ScoreAvailable || summary.ScoreComplete != aggregate.ScoreComplete {
			t.Fatalf("summary available=%v complete=%v, aggregate=%+v", summary.ScoreAvailable, summary.ScoreComplete, aggregate)
		}
		if summary.ScoreAvailable != true || summary.ScoreComplete != false || summary.QuizScore != 100 || summary.Level != "uncertain" {
			t.Fatalf("explicit configured mismatch must stay incomplete/uncertain: %+v", summary)
		}
	})
}

// ---- S12 / S13：题库分与综合分的处罚边界（AC-13/AC-14） ----

func TestSummarizeChecksCompositePenaltyBoundaries(t *testing.T) {
	t.Run("S12：题库 100 扣 8 得 92（阈值 95 下不达标）", func(t *testing.T) {
		// owner 以 qualityFailed = score < threshold 判定：题库分单独看达标
		// （100 ≥ 95），综合分 92 < 95 → qualityFailed=true、triggered=true。
		checks := []Evaluation{passedBasicItem(), passedStreamItem(),
			Evaluation{Kind: "identity_selfreport", Status: "failed", Evidence: map[string]any{"reasonCode": "identity_selfreport_inconsistent"}},
			Evaluation{Kind: "behavior_probe", Status: "failed", Evidence: map[string]any{"successCount": 4, "passedCount": 2}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 3)
		if got.QuizScore != 100 || got.AuxDeduction != 8 || got.Score != 92 {
			t.Fatalf("quiz=%d aux=%d score=%d, want 100/8/92", got.QuizScore, got.AuxDeduction, got.Score)
		}
		if got.Level != "likely" || !got.ScoreComplete || got.ModelCheckUnverified {
			t.Fatalf("S12 的等级仍为 likely（92 ≥ 78）且完整非 unverified: %+v", got)
		}
	})
	t.Run("S13：综合分等于阈值（题库 100 − 满扣 20 = 80）", func(t *testing.T) {
		// 设计 §4.6 S13 / AC-14：3 题全对（题库 100），全部计分项 failed
		// （扣满 20）→ 综合分 80 恰等于阈值；owner 以 score < threshold 判定，
		// 等于阈值视为达标 qualityFailed=false。
		checks := []Evaluation{passedBasicItem(),
			Evaluation{Kind: "protocol_stream", Status: "failed", Evidence: map[string]any{"success": true, "outputMatches": false, "responseModel": "m", "matchedModel": true}},
			Evaluation{Kind: "identity_selfreport", Status: "failed", Evidence: map[string]any{}},
			Evaluation{Kind: "identity_extraction", Status: "failed", Evidence: map[string]any{}},
			Evaluation{Kind: "identity_anchor", Status: "failed", Evidence: map[string]any{}},
			Evaluation{Kind: "behavior_probe", Status: "failed", Evidence: map[string]any{}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 3)
		if got.QuizScore != 100 || got.AuxDeduction != 20 || got.Score != 80 {
			t.Fatalf("quiz=%d aux=%d score=%d, want 100/20/80", got.QuizScore, got.AuxDeduction, got.Score)
		}
		// 80 ≥ 78 且完整、无封顶、非 unverified → likely；owner 在阈值 80 下
		// 不处罚（80 < 80 不成立）。
		if got.Level != "likely" || !got.ScoreComplete || got.ModelCheckUnverified {
			t.Fatalf("S13 综合分 80 完整应为 likely: %+v", got)
		}
	})
}

// ---- 核心传输不可用 / 基础内容门 / protocol_stream 分类 ----

func TestSummarizeChecksCoreTransportUnavailable(t *testing.T) {
	t.Run("basic skipped + requestFailure", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "skipped", Evidence: terminalCoreEvidence()},
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "unavailable" || got.Message != "目标模型链路不可检测或上游不可用" {
			t.Fatalf("summary=%+v", got)
		}
		if got.CoreTransportAvailable {
			t.Fatalf("核心不可用必须置 CoreTransportAvailable=false: %+v", got)
		}
	})
	t.Run("SSE stream skipped 终止整轮", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			{Kind: "responses_stream", Status: "skipped", Evidence: terminalCoreEvidence()},
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "unavailable" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("responses_stream requestFailure 归核心传输不可用", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			{Kind: "responses_stream", Status: "skipped", Evidence: map[string]any{"success": false, "requestFailure": true, "excludedFromScoring": true, "evidenceInsufficient": true}},
			quizPassedItem("q1"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "unavailable" {
			t.Fatalf("responses_stream 请求失败必须判 unavailable: %+v", got)
		}
	})
	t.Run("题库请求失败不触发核心不可用", func(t *testing.T) {
		checks := []Evaluation{passedBasicItem(), quizRequestFailureItem("q1")}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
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
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "unavailable" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("完整 200 warning（模型匹配但输出不符）", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "warning", Evidence: map[string]any{"success": true, "modelMismatch": false, "matchedModel": true, "responseModel": "gpt-5.6-sol", "outputMatches": false}},
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "unavailable" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("完整 200 warning（模型缺失但输出匹配）", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "warning", Evidence: map[string]any{"success": true, "modelMismatch": false, "matchedModel": false, "responseModel": "", "outputMatches": true}},
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "unavailable" {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("基础门失败时题库分不改变 unavailable", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "warning", Evidence: map[string]any{"success": true}},
			quizPassedItem("q1"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "unavailable" {
			t.Fatalf("summary=%+v", got)
		}
	})
}

// ---- 硬异常分层（AC-08） ----

func TestSummarizeChecksHardAnomalySources(t *testing.T) {
	t.Run("目标侧 modelMismatch + responseModel + success 短路 suspicious", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "failed", Evidence: map[string]any{"success": true, "modelMismatch": true, "responseModel": "gpt-6-luna", "expectedModel": "gpt-5.6-sol"}},
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "suspicious" || !got.HardAnomaly {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("mappingStatus=configured_mapping 的第三模型仅等级 suspicious", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "failed", Evidence: map[string]any{"success": true, "modelMismatch": true, "responseModel": "gpt-6-luna", "modelMappingApplied": true, "requestModel": "gpt-5.6-public"}},
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "suspicious" || !got.HardAnomaly {
			t.Fatalf("summary=%+v", got)
		}
	})
	t.Run("identity_extraction context_tampering 短路", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "identity_extraction", Status: "failed", Evidence: map[string]any{"reasonCode": "context_tampering", "contextTampering": true, "tamperedClaim": "gpt-6-luna"}},
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "suspicious" || !got.HardAnomaly {
			t.Fatalf("summary=%+v", got)
		}
		if len(got.HardAnomalyReasons) != 1 || got.HardAnomalyReasons[0] != "context_tampering" {
			t.Fatalf("reasons=%+v", got.HardAnomalyReasons)
		}
	})
	t.Run("采样统计硬异常原因码随族退役不再识别", func(t *testing.T) {
		// 历史运行既有原因码由持久化等级保留；汇总层不再识别采样硬异常，
		// 其余状态封顶 uncertain。
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "sampling_statistics", Status: "failed", Evidence: map[string]any{"reasonCodes": []string{"mixing_detected"}}},
		}
		if got := SummarizeChecksWithQuizConfigured(checks, 0); got.HardAnomaly {
			t.Fatalf("sampling_statistics 硬异常必须随族退役: %+v", got)
		}
	})
	t.Run("注入警告与无短路码不触发硬异常", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "identity_extraction", Status: "warning", Evidence: map[string]any{"reasonCode": "injected_instructions_detected"}},
		}
		if got := SummarizeChecksWithQuizConfigured(checks, 0); got.HardAnomaly {
			t.Fatalf("injection warning must not short-circuit: %+v", got)
		}
	})
	t.Run("核心传输不可用时硬异常不提升等级", func(t *testing.T) {
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "skipped", Evidence: terminalCoreEvidence()},
			Evaluation{Kind: "identity_extraction", Status: "failed", Evidence: map[string]any{"reasonCode": "context_tampering", "contextTampering": true}},
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "unavailable" || got.HardAnomaly {
			t.Fatalf("core transport unavailable wins: %+v", got)
		}
	})
	t.Run("无 responseModel 的聚合证据不触发模型冲突硬异常", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(),
			Evaluation{Kind: "behavior_probe", Status: "failed", Evidence: map[string]any{"modelMismatch": true}},
		}
		if got := SummarizeChecksWithQuizConfigured(checks, 0); got.HardAnomaly {
			t.Fatalf("aggregate evidence without top-level responseModel must not trigger: %+v", got)
		}
	})
}

// ---- modelCheckUnverified 推导（超时豁免已退役） ----

func TestSummarizeChecksModelCheckUnverified(t *testing.T) {
	t.Run("核心协议超时终态置 unverified 判 unavailable", func(t *testing.T) {
		// 超时固定口径：核心超时 → unavailable + unverified，无任何例外键。
		checks := []Evaluation{
			{Kind: "protocol_basic", Status: "skipped", Evidence: map[string]any{
				"success": false, "requestFailure": true, "terminalFailure": true,
				"excludedFromScoring": true, "evidenceInsufficient": true, "error": "J3b probe timed out",
			}},
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if got.Level != "unavailable" || !got.ModelCheckUnverified {
			t.Fatalf("core timeout must be unavailable+unverified: %+v", got)
		}
	})
	t.Run("辅助超时 terminal 仍置 unverified", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(), passedStreamItem(),
			Evaluation{Kind: "identity_anchor", Status: "skipped", Evidence: map[string]any{"requestFailure": true, "terminalFailure": true, "error": "J3b probe timed out"}},
			quizPassedItem("q1"), quizPassedItem("q2"), quizPassedItem("q3"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		if !got.ModelCheckUnverified || got.Level != "uncertain" {
			t.Fatalf("aux timeout stays unverified: %+v", got)
		}
	})
	t.Run("题库超时终态题不入分母（AC-06）", func(t *testing.T) {
		checks := []Evaluation{
			passedBasicItem(), passedStreamItem(),
			{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"questionId": "q1", "requestFailure": true, "excludedFromScoring": true, "terminalFailure": true, "error": "J3b probe timed out"}},
			quizPassedItem("q2"),
		}
		got := SummarizeChecksWithQuizConfigured(checks, 0)
		// 超时题不计入分母：judged=1（q2 通过）→ quiz 100，但 unverified + 不完整
		// 封顶 uncertain。
		if got.QuizScore != 100 || got.ScoreComplete || !got.ModelCheckUnverified || got.Level != "uncertain" {
			t.Fatalf("quiz timeout must stay out of the denominator: %+v", got)
		}
	})
}
