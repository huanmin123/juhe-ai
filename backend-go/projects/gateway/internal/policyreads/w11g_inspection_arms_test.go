package policyreads

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"
	"time"
)

func w11gInspectionStore(t *testing.T, steps []w11gPStep) *InspectionStore {
	t.Helper()
	store, err := NewInspectionStore(w11gOpenScripted(t, steps), func() time.Time { return w11gClock }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestW11GInspectionListPageErrorArms(t *testing.T) {
	ctx := context.Background()
	// 管理行查询失败。
	s := w11gInspectionStore(t, []w11gPStep{{rowsErr: errors.New("w11g policies failed")}})
	if _, err := s.ListPage(ctx); err == nil {
		t.Fatal("policies query error must propagate")
	}
	// 管理行扫描失败（map 值无法进 string 目标）。
	s = w11gInspectionStore(t, []w11gPStep{{cols: makeCols(7), rows: [][]driver.Value{makeRowBad(7)}}})
	if _, err := s.ListPage(ctx); err == nil {
		t.Fatal("policies scan error must propagate")
	}
	// 存储行 action 损坏。
	row := makeRowStrings(7)
	row[2], row[3] = int64(1), int64(10)
	row[5] = "bogus-action"
	s = w11gInspectionStore(t, []w11gPStep{{cols: makeCols(7), rows: [][]driver.Value{row}}})
	if _, err := s.ListPage(ctx); err == nil {
		t.Fatal("bad action must fail")
	}
	// rows.Next 中途失败。
	s = w11gInspectionStore(t, []w11gPStep{{cols: makeCols(7), rows: [][]driver.Value{row}, nextErr: errors.New("w11g rows failed")}})
	if _, err := s.ListPage(ctx); err == nil {
		t.Fatal("rows error must propagate")
	}
}

func TestW11GInspectionFindDetailErrorArms(t *testing.T) {
	ctx := context.Background()
	// 空白 ID → nil。
	s := w11gInspectionStore(t, nil)
	if detail, err := s.FindDetail(ctx, "  "); detail != nil || err != nil {
		t.Fatalf("blank id detail=%v err=%v", detail, err)
	}
	// Built-in rules need no vendor lookup.
	if d, err := s.FindDetail(ctx, "default_gpt_cyber_policy"); err != nil || d == nil || d.ProtocolCode != "openai" {
		t.Fatalf("protocol-only default detail=%v err=%v", d, err)
	}
	// 管理行查询失败。
	s = w11gInspectionStore(t, []w11gPStep{{rowsErr: errors.New("w11g detail failed")}})
	if _, err := s.FindDetail(ctx, "rip_w11g"); err == nil {
		t.Fatal("detail query error must propagate")
	}
	// 存储行损坏：action/match 非法逐个触发。
	for i, mod := range []func(row []driver.Value){
		func(row []driver.Value) { row[6] = "bogus-action" },
		func(row []driver.Value) { row[5] = "bad-json" },
	} {
		row := w11gPatchRow()
		mod(row)
		s = w11gInspectionStore(t, []w11gPStep{{cols: makeCols(9), rows: [][]driver.Value{row}}})
		if _, err := s.FindDetail(ctx, "rip_w11g"); err == nil {
			t.Fatalf("case %d must fail", i)
		}
	}
}

func TestW11GInspectionNormalizeArms(t *testing.T) {
	validMatch := map[string]any{"jsonPathsExists": []any{"error"}}
	cases := []struct {
		name  string
		input inspectionMergedInput
	}{
		{"protocol", inspectionMergedInput{ProtocolCode: "", Name: "w11g", Match: validMatch, Action: "retry_no_avoidance"}},
		{"protocolUnsupported", inspectionMergedInput{ProtocolCode: "bogus", Name: "w11g", Match: validMatch, Action: "retry_no_avoidance"}},
		{"name", inspectionMergedInput{ProtocolCode: "openai", Name: " ", Match: validMatch, Action: "retry_no_avoidance"}},
		{"priority", inspectionMergedInput{ProtocolCode: "openai", Name: "w11g", Priority: 10000, Match: validMatch, Action: "retry_no_avoidance"}},
		{"matchEmpty", inspectionMergedInput{ProtocolCode: "openai", Name: "w11g", Priority: 100, Match: map[string]any{}, Action: "retry_no_avoidance"}},
		{"action", inspectionMergedInput{ProtocolCode: "openai", Name: "w11g", Priority: 100, Match: validMatch, Action: "bogus"}},
		{"notes", inspectionMergedInput{ProtocolCode: "openai", Name: "w11g", Priority: 100, Match: validMatch, Action: "retry_no_avoidance", Notes: "  "}},
	}
	for _, testCase := range cases {
		if _, err := normalizeInspectionInput(testCase.input); err == nil {
			t.Fatalf("case %s must fail", testCase.name)
		}
	}
	// match 规范化错误细节：clientProfiles 不支持、列表超 50 项、元素空。
	bigList := make([]any, 51)
	for i := range bigList {
		bigList[i] = "x"
	}
	if _, err := normalizeInspectionInput(inspectionMergedInput{ProtocolCode: "openai", Name: "w11g", Priority: 100, Match: map[string]any{"jsonPathsExists": []any{string(make([]byte, 200))}}, Action: "retry_no_avoidance"}); err != nil {
		t.Fatalf("200 character matcher: %v", err)
	}
	for name, match := range map[string]map[string]any{
		"clientProfiles": {"clientProfiles": []any{"bogus"}, "jsonPathsExists": []any{"error"}},
		"tooMany":        {"jsonPathsExists": bigList},
		"emptyItem":      {"jsonPathsExists": []any{" "}},
		"longItem":       {"jsonPathsExists": []any{string(make([]byte, 201))}},
		"notList":        {"jsonPathsExists": "not-list"},
	} {
		if _, err := normalizeInspectionInput(inspectionMergedInput{ProtocolCode: "openai", Name: "w11g", Priority: 100, Match: match, Action: "retry_no_avoidance"}); err == nil {
			t.Fatalf("match case %s must fail", name)
		}
	}
}

func TestW11GInspectionCreateAndPatchArms(t *testing.T) {
	ctx := context.Background()
	validInput := &InspectionCreateInput{Name: "w11g 规则", ProtocolCode: "openai", Match: map[string]any{"jsonPathsExists": []any{"error"}}, Action: "retry_no_avoidance"}
	// 容量检查查询失败。
	s := w11gInspectionStore(t, []w11gPStep{{rowsErr: errors.New("w11g capacity failed")}})
	if _, err := s.Create(ctx, validInput); err == nil {
		t.Fatal("capacity query error must propagate")
	}
	// 容量检查 rows 中途失败。
	s = w11gInspectionStore(t, []w11gPStep{{cols: []string{"id"}, nextErr: errors.New("w11g rows failed")}})
	if _, err := s.Create(ctx, validInput); err == nil {
		t.Fatal("capacity rows error must propagate")
	}
	// 规范化失败（缺协议）。
	s = w11gInspectionStore(t, []w11gPStep{{}})
	if _, err := s.Create(ctx, &InspectionCreateInput{Name: "w11g", Match: validInput.Match, Action: "retry_no_avoidance"}); err == nil {
		t.Fatal("normalize error must propagate")
	}
	// INSERT 失败。
	s = w11gInspectionStore(t, []w11gPStep{{}, {execErr: errors.New("w11g insert failed")}})
	if _, err := s.Create(ctx, validInput); err == nil {
		t.Fatal("insert error must propagate")
	}
	// Patch：查询失败。
	s = w11gInspectionStore(t, []w11gPStep{{rowsErr: errors.New("w11g patch select failed")}})
	if _, err := s.Patch(ctx, "rip_w11g", &InspectionPatch{ExpectedAt: "2026-09-01T00:00:00.000Z", SetFields: map[string]bool{}}); err == nil {
		t.Fatal("patch select error must propagate")
	}
	// Patch：时间戳非法。
	row := w11gPatchRow()
	row[8] = "bad-time"
	s = w11gInspectionStore(t, []w11gPStep{{cols: makeCols(9), rows: [][]driver.Value{row}}})
	if _, err := s.Patch(ctx, "rip_w11g", &InspectionPatch{ExpectedAt: "bad-time", SetFields: map[string]bool{"name": true}, Name: ptrString("w11g 新")}); err == nil {
		t.Fatal("bad timestamp must fail patch")
	}
	// Patch：UPDATE 失败与影响行数 0。
	row = w11gPatchRow()
	s = w11gInspectionStore(t, []w11gPStep{{cols: makeCols(9), rows: [][]driver.Value{row}}, {execErr: errors.New("w11g update failed")}})
	if _, err := s.Patch(ctx, "rip_w11g", &InspectionPatch{ExpectedAt: "2026-09-01T00:00:00.000Z", SetFields: map[string]bool{"name": true}, Name: ptrString("w11g 新")}); err == nil {
		t.Fatal("update error must propagate")
	}
	s = w11gInspectionStore(t, []w11gPStep{{cols: makeCols(9), rows: [][]driver.Value{row}}, {affected: 0}})
	outcome, err := s.Patch(ctx, "rip_w11g", &InspectionPatch{ExpectedAt: "2026-09-01T00:00:00.000Z", SetFields: map[string]bool{"name": true}, Name: ptrString("w11g 新")})
	if err != nil || outcome.Status != "conflict" {
		t.Fatalf("affected=0 outcome=%+v err=%v", outcome, err)
	}
}

// w11gPatchRow 构造 Patch/FindDetail 的 9 列管理行（enabled/priority 为 int）。
func w11gPatchRow() []driver.Value {
	row := makeRowStrings(9)
	row[2] = int64(0)
	row[3] = int64(100)
	row[4] = "openai"
	row[5] = `{"jsonPathsExists":["error"]}`
	row[6] = "retry_no_avoidance"
	row[8] = "2026-09-01T00:00:00.000Z"
	return row
}
