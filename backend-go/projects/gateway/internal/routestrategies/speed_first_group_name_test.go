package routestrategies

// T360①：速度优先运行态条目的分组名投影单测。纯函数臂本地可跑；handler 级
// 臂走 pgtestkit 真实 PG（JUHE_AI_TEST_EXTERNAL 授权门，默认跳过），覆盖
// 「分组存在 → groupName 回显」与「分组已删 / 查不到 → groupName 缺席」。

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestAttachSpeedFirstGroupNames(t *testing.T) {
	items := []SpeedFirstRuntimeItem{
		{AccountID: "acc-1", Scope: SpeedFirstRuntimeScope("rs-1", "grp-live")},
		{AccountID: "acc-2", Scope: SpeedFirstRuntimeScope("rs-1", "grp-gone")},
	}

	attached := attachSpeedFirstGroupNames(items, map[string]string{"grp-live": "在线分组"})
	if attached[0].GroupName == nil || *attached[0].GroupName != "在线分组" {
		t.Fatalf("存在分组应回显名称：%v", attached[0].GroupName)
	}
	if attached[1].GroupName != nil {
		t.Fatalf("查不到分组应缺席（前端显示中文占位）：%v", attached[1].GroupName)
	}
	// 输入 items 的原值不被就地修改（去重后的条目直接进 wire）。
	if items[0].GroupName != nil {
		t.Fatalf("回填不应就地修改输入条目：%v", items[0].GroupName)
	}

	// 名称表为空（无分组 ID 或查询空结果）时全部缺席。
	empty := attachSpeedFirstGroupNames(items, map[string]string{})
	if empty[0].GroupName != nil || empty[1].GroupName != nil {
		t.Fatalf("空名称表应全部缺席：%v / %v", empty[0].GroupName, empty[1].GroupName)
	}
}

func TestSpeedFirstGroupIDs(t *testing.T) {
	items := []SpeedFirstRuntimeItem{
		{Scope: SpeedFirstRuntimeScope("rs-1", "grp-a")},
		{Scope: SpeedFirstRuntimeScope("rs-1", "grp-a")},
		{Scope: SpeedFirstRuntimeScope("rs-1", "grp-b")},
		{Scope: SpeedFirstRuntimeScope("rs-1", "")},
	}
	ids := speedFirstGroupIDs(items)
	if len(ids) != 2 || ids[0] != "grp-a" || ids[1] != "grp-b" {
		t.Fatalf("分组 ID 应去重且跳过空值：%v", ids)
	}
}

func TestSpeedFirstRuntimeGroupNameProjection(t *testing.T) {
	facade := &wlRuntimeFacade{available: true, items: []SpeedFirstRuntimeItem{
		{AccountID: "acc-t360-live", Scope: SpeedFirstRuntimeScope("rs-t360", ""),
			DegradedUntil: "2026-12-15T10:00:00.000Z", Reason: "slow", Dimension: "first_byte", Source: "strategy"},
		{AccountID: "acc-t360-gone", Scope: SpeedFirstRuntimeScope("rs-t360", "grp-t360-gone"),
			DegradedUntil: "2026-12-15T10:00:00.000Z", Reason: "slow", Dimension: "first_byte", Source: "strategy"},
	}}
	env := newTestEnvFull(t, facade)
	admin := env.login(t, "t360-group", "root-pass", "super_admin")
	// 「在线分组」用真实夹具组；「grp-t360-gone」从未创建，模拟分组在降级
	// 发生后被删除的运行态条目。
	liveGroup := env.createGroup(t, admin, "t360 在线分组", true)
	facade.items[0].Scope = SpeedFirstRuntimeScope("rs-t360", liveGroup)
	env.exec(t, `INSERT INTO route_strategies (id, system_account_id, name, mode, status, is_default, config_json, created_at, updated_at)
		VALUES ('rs-t360', ?, 't360 速度优先', 'normal', 'active', 0,
			'{"schedulingPreference":"speed_first","firstByteDeadlineMs":30000}',
			'2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`, admin)

	code, payload := env.do(t, http.MethodGet, "/__aisys__/api/route-strategies/rs-t360/speed-first-runtime", "")
	if code != http.StatusOK {
		t.Fatalf("speed-first-runtime = %d %v", code, payload)
	}
	raw, err := json.Marshal(payload["items"])
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("应返回两条运行态条目：%d", len(items))
	}
	byGroup := map[string]map[string]any{}
	for _, item := range items {
		scope, _ := item["scope"].(map[string]any)
		groupID, _ := scope["groupId"].(string)
		byGroup[groupID] = item
	}
	if name, _ := byGroup[liveGroup]["groupName"].(string); name != "t360 在线分组" {
		t.Fatalf("存在分组应回显 groupName=夹具组名：%v", byGroup[liveGroup])
	}
	if _, present := byGroup["grp-t360-gone"]["groupName"]; present {
		t.Fatalf("已删除分组不应带 groupName：%v", byGroup["grp-t360-gone"])
	}
}
