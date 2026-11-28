package accountmodel

import (
	"reflect"
	"testing"
)

// §7.1 投影：exact 支持项直接出现（目录外也出现）；prefix 支持项只投影目录
// 中命中的具体名，不返回星号字面量；目录无匹配不显示该模式。
func TestProjectDeclaredModelsSupportItems(t *testing.T) {
	got := ProjectDeclaredModels(
		[]string{"gpt-4o", "outside-model"},
		[]string{"claude-*", "gemini-*"},
		nil,
		[]string{"gpt-4o", "claude-sonnet-4", "claude-opus-4", "gpt-4o-mini"},
	)
	want := []string{"claude-opus-4", "claude-sonnet-4", "gpt-4o", "outside-model"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ProjectDeclaredModels = %v, want %v", got, want)
	}
	if got := ProjectDeclaredModels([]string{"only"}, []string{"none-*"}, nil, nil); !reflect.DeepEqual(got, []string{"only"}) {
		t.Fatalf("空目录只保留 exact 支持项: %v", got)
	}
}

// §7.1 映射投影：exact 源直接加入；prefix→exact 无有限投影；prefix→prefix
// 按目标前缀替换；停用/恒等/越界 pair/非法产物不加入。
func TestProjectDeclaredModelsMappings(t *testing.T) {
	catalog := []string{"wan3.0-video", "wan3.0-image", "seedance-1.0", "gpt-4o"}
	mappings := []Mapping{
		{SourceModel: "company-image", SourceEndpointFamily: FamilyImages, TargetModel: "seedance-1.0", TargetEndpointFamily: FamilyImages, Enabled: true},
		{SourceModel: "alias-video", SourceEndpointFamily: FamilyVideoGeneration, TargetModel: "wan3.0-video", TargetEndpointFamily: FamilyVideoGeneration, Enabled: true},
		{SourceModel: "company-*", SourceMatchMode: MatchModePrefix, SourceEndpointFamily: FamilyVideoGeneration, TargetModel: "wan3.0-*", TargetMatchMode: MatchModePrefix, TargetEndpointFamily: FamilyVideoGeneration, Enabled: true},
		{SourceModel: "fixed-*", SourceMatchMode: MatchModePrefix, SourceEndpointFamily: FamilyVideoGeneration, TargetModel: "seedance-1.0", TargetMatchMode: MatchModeExact, TargetEndpointFamily: FamilyVideoGeneration, Enabled: true},
		{SourceModel: "off-*", SourceMatchMode: MatchModePrefix, SourceEndpointFamily: FamilyVideoGeneration, TargetModel: "wan3.0-*", TargetMatchMode: MatchModePrefix, TargetEndpointFamily: FamilyVideoGeneration, Enabled: false},
		{SourceModel: "same", SourceEndpointFamily: FamilyChatCompletions, TargetModel: "same", TargetEndpointFamily: FamilyChatCompletions, Enabled: true},
		{SourceModel: "bad-cross", SourceEndpointFamily: FamilyChatCompletions, TargetModel: "gpt-4o", TargetEndpointFamily: FamilyResponses, Enabled: true},
		{SourceModel: "bad**", SourceMatchMode: MatchModePrefix, SourceEndpointFamily: FamilyVideoGeneration, TargetModel: "wan3.0-*", TargetMatchMode: MatchModePrefix, TargetEndpointFamily: FamilyVideoGeneration, Enabled: true},
	}
	got := ProjectDeclaredModels(nil, nil, mappings, catalog)
	want := []string{"alias-video", "company-image", "company-video"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ProjectDeclaredModels mappings = %v, want %v", got, want)
	}
}

// ProjectAccounts 按账户分桶：纯通配账户（无 exact 锚点）整体不贡献成员，
// 即使它的 prefix 能命中目录；同组其它有锚点账户照常投影。
func TestProjectAccountsSkipsAccountsWithoutExactAnchor(t *testing.T) {
	accounts := []AccountDeclarations{
		{ExactSupports: []string{"anchor"}, PrefixSupports: []string{"ok-*"}},
		{PrefixSupports: []string{"evil-*"}}, // 无 exact 锚点：数据异常
	}
	got := ProjectAccounts(accounts, []string{"ok-1", "evil-1"})
	want := []string{"anchor", "ok-1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ProjectAccounts = %v, want %v", got, want)
	}
}

// mappingRewriteIsIdentity 的 prefix 判断依赖目标名带星；投影层对 exact 源 →
// prefix 目标（非法配置）直接跳过，不把源名当成可请求别名展示。
func TestProjectDeclaredModelsSkipsExactToPrefix(t *testing.T) {
	got := ProjectDeclaredModels(nil, nil, []Mapping{{
		SourceModel: "client-alias", SourceEndpointFamily: FamilyChatCompletions,
		TargetModel: "gpt-*", TargetMatchMode: MatchModePrefix, TargetEndpointFamily: FamilyChatCompletions, Enabled: true,
	}}, []string{"gpt-4o"})
	if len(got) != 0 {
		t.Fatalf("exact→prefix 非法映射不得投影: %v", got)
	}
}
