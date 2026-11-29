package main

// --decide-manifest 批量决策（T255）的单元测试：纯文件/内存操作，不连库。
// 覆盖：block 占位按 kind 批量转换、已决策项不动、需 target 的动作拒绝、
// --decision 解析校验、DiffHash/Hash 不因决策转换而变（upgrade Preflight
// 复核的是阻塞键集哈希，决策内容不参与）、真实文件往返退出码。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/accountconnector"
)

func TestDecideManifestItemsBatch(t *testing.T) {
	manifest := accountconnector.Manifest{
		Version:        accountconnector.ManifestVersion,
		SchemaRevision: 38,
		DiffHash:       "sha256:abc",
		Items: []accountconnector.ManifestItem{
			{AccountID: "a1", OldKey: "entry-map:a1:k1", Action: accountconnector.ActionBlock},
			{AccountID: "a1", OldKey: "entry-map:a1:k2", Action: accountconnector.ActionBlock},
			{AccountID: "a2", OldKey: "nk-conflict:a2:k", Action: accountconnector.ActionBlock},
			{AccountID: "a3", OldKey: "health-check:a3:", Action: accountconnector.ActionBlock},
			{AccountID: "a4", OldKey: "entry-map:a4:k3", Action: accountconnector.ActionDiscard},
		},
	}
	hashBefore := manifest.Hash()
	converted, remaining, err := decideManifestItems(&manifest, map[string]string{
		"entry-map":   accountconnector.ActionDiscard,
		"nk-conflict": accountconnector.ActionKeepExisting,
	})
	if err != nil {
		t.Fatalf("批量转换不应报错: %v", err)
	}
	if converted["entry-map"] != 2 || converted["nk-conflict"] != 1 {
		t.Fatalf("转换计数不符: %v", converted)
	}
	if remaining["health-check"] != 1 {
		t.Fatalf("health-check 应剩余 1 项 block，得到 %v", remaining)
	}
	if manifest.Items[0].Action != accountconnector.ActionDiscard ||
		manifest.Items[1].Action != accountconnector.ActionDiscard ||
		manifest.Items[1].Target != "" {
		t.Fatalf("entry-map 占位项应转为 discard: %+v %+v", manifest.Items[0], manifest.Items[1])
	}
	if manifest.Items[2].Action != accountconnector.ActionKeepExisting {
		t.Fatalf("nk-conflict 占位项应转为 keep_existing: %+v", manifest.Items[2])
	}
	if manifest.Items[3].Action != accountconnector.ActionBlock {
		t.Fatalf("未给决策的 kind 必须保持 block 占位: %+v", manifest.Items[3])
	}
	if manifest.Items[4].OldKey != "entry-map:a4:k3" || manifest.Items[4].Action != accountconnector.ActionDiscard {
		t.Fatalf("已决策项不得被改写: %+v", manifest.Items[4])
	}
	if manifest.DiffHash != "sha256:abc" || manifest.SchemaRevision != 38 {
		t.Fatalf("DiffHash/SchemaRevision 必须原样保留: %+v", manifest)
	}
	if manifest.Hash() == hashBefore {
		t.Fatalf("Manifest.Hash 是整包证据哈希，决策转换后必须变化")
	}
}

func TestDecideManifestItemsRejectsUnsupportedBatchActions(t *testing.T) {
	cases := []struct {
		oldKey string
		action string
		want   string
	}{
		{"health-check:a1:", accountconnector.ActionAddExactAnchor, "不支持批量决策"},
		{"health-check:a1:", accountconnector.ActionDiscard, "不支持批量决策"},
		{"entry-map:a1:k", accountconnector.ActionKeepExisting, "批量只接受 discard"},
		{"entry-map:a1:k", accountconnector.ActionMapTo, "批量只接受 discard"},
		{"nk-conflict:a1:k", accountconnector.ActionDiscard, "批量只接受 keep_existing"},
		{"public-map:a1:k", accountconnector.ActionKeepExisting, "批量只接受 discard"},
	}
	for _, testCase := range cases {
		manifest := accountconnector.Manifest{
			Items: []accountconnector.ManifestItem{
				{AccountID: "a1", OldKey: testCase.oldKey, Action: accountconnector.ActionBlock},
			},
		}
		_, _, err := decideManifestItems(&manifest, map[string]string{"health-check": testCase.action, "entry-map": testCase.action, "nk-conflict": testCase.action, "public-map": testCase.action})
		if err == nil || !strings.Contains(err.Error(), testCase.want) {
			t.Fatalf("%s + %s 必须拒绝且含 %q，得到 err=%v", testCase.oldKey, testCase.action, testCase.want, err)
		}
		if manifest.Items[0].Action != accountconnector.ActionBlock {
			t.Fatalf("拒绝时不得改写占位项")
		}
	}
}

func TestParseBatchDecisionsValidation(t *testing.T) {
	for _, raw := range []string{"", "kind", "=discard", "kind=", "a=discard,a=keep_existing"} {
		if _, err := parseBatchDecisions(raw); err == nil {
			t.Fatalf("非法 --decision %q 必须报错", raw)
		}
	}
	decisions, err := parseBatchDecisions("entry-map=discard, public-map = keep_existing")
	if err != nil {
		t.Fatalf("合法 --decision 解析失败: %v", err)
	}
	if decisions["entry-map"] != accountconnector.ActionDiscard ||
		decisions["public-map"] != accountconnector.ActionKeepExisting {
		t.Fatalf("解析结果不符: %v", decisions)
	}
}

func TestRunDecideManifestFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest.json")
	source := accountconnector.Manifest{
		Version:        accountconnector.ManifestVersion,
		SchemaRevision: 38,
		DiffHash:       "sha256:def",
		Items: []accountconnector.ManifestItem{
			{AccountID: "a1", OldKey: "entry-map:a1:k1", Action: accountconnector.ActionBlock},
			{AccountID: "a2", OldKey: "nk-conflict:a2:k", Action: accountconnector.ActionBlock},
		},
	}
	encoded, err := json.MarshalIndent(source, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	hashBefore := source.Hash()

	// 部分处置：entry-map 转 discard，nk-conflict 无决策 → exit 1
	if code := runDecideManifest(path, "", "entry-map=discard"); code != 1 {
		t.Fatalf("剩余 block 占位必须 exit 1，得到 %d", code)
	}
	// 全部处置：exit 0，文件可读回、DiffHash 保留、证据 Hash 已随决策变化
	if code := runDecideManifest(path, "", "entry-map=discard,nk-conflict=keep_existing"); code != 0 {
		t.Fatalf("全部处置必须 exit 0，得到 %d", code)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decided accountconnector.Manifest
	if err := json.Unmarshal(raw, &decided); err != nil {
		t.Fatal(err)
	}
	if decided.Items[0].Action != accountconnector.ActionDiscard ||
		decided.Items[1].Action != accountconnector.ActionKeepExisting ||
		decided.Items[1].Target != "" {
		t.Fatalf("决策写回不符: %+v", decided.Items)
	}
	if decided.DiffHash != "sha256:def" {
		t.Fatalf("DiffHash 必须原样保留（Preflight 哈希复核语义）")
	}
	if decided.Hash() == hashBefore {
		t.Fatalf("Manifest.Hash 是整包证据哈希，决策后必须变化")
	}

	// 用法错误：缺 --manifest-in / 非法 --decision → exit 2
	if code := runDecideManifest("", "", "entry-map=discard"); code != 2 {
		t.Fatalf("缺 --manifest-in 必须 exit 2，得到 %d", code)
	}
	if code := runDecideManifest(path, "", "not-a-pair"); code != 2 {
		t.Fatalf("非法 --decision 必须 exit 2，得到 %d", code)
	}
}
