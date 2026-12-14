package systemteams

// T360③：系统团队操作日志的 ResourceName 投影。写入点回填事务内已掌握的
// 团队名（Outcome.Name，不进 API wire）；走 pgtestkit 真实 PG
// （JUHE_AI_TEST_EXTERNAL 授权门，默认跳过）。

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authz"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/businessauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckauth"
)

type rnSink struct {
	mu      sync.Mutex
	entries []authsys.OperationLogEntry
}

func (s *rnSink) Record(entry authsys.OperationLogEntry, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, entry)
}

func (s *rnSink) recorded() []authsys.OperationLogEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]authsys.OperationLogEntry{}, s.entries...)
}

func TestSystemTeamsRouteResourceName(t *testing.T) {
	env := newResourceNameEnv(t)
	env.login(t, "rn-admin", "root-pass", "super_admin")

	// create：既有 ResourceName 契约保持（真实团队名）。
	teamID, _ := env.createTeamViaRoute(t, "投影团队")

	mutationRevision := env.teamRevision(t, teamID)
	code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/system-teams/"+teamID,
		`{"name":"投影团队二","expectedUpdatedAt":"`+mutationRevision+`"}`)
	if code != http.StatusOK {
		t.Fatalf("patch: %d %v", code, payload)
	}

	// add_members：成员是真实系统账户（login 返回的账户 ID）。
	revision := env.teamRevision(t, teamID)
	memberAccountID := env.login(t, "rn-member", "root-pass", "user")
	env.as("rn-admin")
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/system-teams/"+teamID+"/members",
		`{"systemAccountIds":["`+memberAccountID+`"],"expectedUpdatedAt":"`+revision+`"}`)
	if code != http.StatusOK {
		t.Fatalf("add members: %d %v", code, payload)
	}

	// remove_member。
	revision = env.teamRevision(t, teamID)
	memberID := env.memberIDs(t, teamID)[0]
	code, payload = env.do(t, http.MethodDelete, "/__aisys__/api/system-teams/"+teamID+"/members/"+memberID,
		`{"expectedUpdatedAt":"`+revision+`"}`)
	if code != http.StatusOK {
		t.Fatalf("remove member: %d %v", code, payload)
	}

	// dissolve。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/my-teams/"+teamID+"/dissolve", "")
	if code != http.StatusOK {
		t.Fatalf("dissolve: %d %v", code, payload)
	}

	// 断言：五条日志（含 create）的 ResourceName 均为事务内真实团队名。
	byAction := map[string]authsys.OperationLogEntry{}
	for _, entry := range env.sink.recorded() {
		byAction[entry.Action] = entry
	}
	for _, action := range []string{"create", "update", "add_members", "remove_member", "dissolve"} {
		entry, ok := byAction[action]
		if !ok {
			t.Fatalf("%s 日志缺失: %#v", action, byAction)
		}
		want := "投影团队二"
		if action == "create" {
			want = "投影团队"
		}
		if entry.ResourceName != want {
			t.Fatalf("%s 应携带真实团队名 %q: %q", action, want, entry.ResourceName)
		}
	}
}

// rnEnv 在标准 testEnv 外挂一个操作日志 sink（标准 env 的 Deps 不带 Sink）。
type rnEnv struct {
	*testEnv
	sink *rnSink
}

// newResourceNameEnv 复制 newTestEnv 的装配（pgtestkit 夹具库 + 真实路由挂载），
// Deps 额外携带 rnSink 以断言操作日志 ResourceName。
func newResourceNameEnv(t *testing.T) *rnEnv {
	t.Helper()
	db := newSystemTeamsPGDatabase(t)
	service, err := businessauth.New(db, modelcheckauth.Postgres, time.Now, businessauth.OwnerGate{Confirmed: true, SchemaReady: true})
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := authsys.NewAccountStore(db, modelcheckauth.Postgres, nil)
	if err != nil {
		t.Fatal(err)
	}
	authDeps := &authsys.Deps{
		Port: service, Accounts: accounts, Captcha: modelcheckauth.NewCaptchaService(nil),
		LoginGuard: modelcheckauth.NewLoginGuard(nil), CaptchaDisabled: true,
	}
	authzStore, err := authz.NewStore(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	authzStore.AttachRevisionSecret("test-systemteams-resource-name-secret")
	stats := &statsSpy{}
	inval := &invalSpy{}
	store, err := NewStore(db, nil, authzStore, WithSideEffects(stats, inval))
	if err != nil {
		t.Fatal(err)
	}
	sink := &rnSink{}
	teamsDeps := &Deps{Store: store, Sink: sink, Auth: authDeps}
	k := kernel.New(kernel.Options{CompressionDisabled: true})
	authDeps.MountAuth(k, "lax", false)
	teamsDeps.Mount(k)
	server := httptest.NewServer(k.Handler())
	t.Cleanup(server.Close)
	env := &testEnv{deps: authDeps, store: store, authz: authzStore, k: k, server: server, jars: map[string]map[string]string{}, stats: stats, inval: inval}
	return &rnEnv{testEnv: env, sink: sink}
}
