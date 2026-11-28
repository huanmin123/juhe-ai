package playground

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"
)

func TestVideoWorkbenchGenerationSettingsValidation(t *testing.T) {
	rows := []KeyModelRow{{ModelID: "chat", Kind: KindChat, ChatCompletions: true}, {ModelID: "doubao-seedance-2-0-260128", Kind: KindVideo, ProviderCode: "volcengine"}}
	valid := VideoWorkbenchGenerationSettings{TextModelID: "chat", VideoModelID: "doubao-seedance-2-0-260128", AspectRatio: "16:9", Resolution: "720p", DurationMin: 4, DurationMax: 15, TargetTotalDuration: 30}
	cases := []struct {
		name     string
		settings VideoWorkbenchGenerationSettings
		want     bool
	}{
		{"valid", valid, true},
		{"missing text model", func() VideoWorkbenchGenerationSettings { v := valid; v.TextModelID = "missing"; return v }(), false},
		{"missing video model", func() VideoWorkbenchGenerationSettings { v := valid; v.VideoModelID = "missing"; return v }(), false},
		{"invalid resolution", func() VideoWorkbenchGenerationSettings { v := valid; v.Resolution = "bad"; return v }(), false},
		{"missing minimum", func() VideoWorkbenchGenerationSettings { v := valid; v.DurationMin = 0; return v }(), false},
		{"range outside capability", func() VideoWorkbenchGenerationSettings { v := valid; v.DurationMax = 16; return v }(), false},
		// targetTotalDuration 已不是拆镜契约：兼容读取、绝不参与校验与规划
		//（storyboardDurationPlanOf），非法值也不拒绝设置保存。
		{"total duration ignored", func() VideoWorkbenchGenerationSettings { v := valid; v.TargetTotalDuration = 601; return v }(), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateVideoWorkbenchGenerationSettings(rows, &tc.settings); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVideoWorkbenchSetFormatDispatchPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	store := NewPGVideoWorkbenchStore(db)
	settings := &VideoWorkbenchGenerationSettings{AspectRatio: "16:9", Resolution: "720p"}
	set, err := store.CreateSet(context.Background(), "sys_user_1", "集", "简介", "剧本", "key_1", settings)
	if err != nil {
		t.Fatal(err)
	}
	dispatch := &mockDispatch{script: []scriptedResponse{{Body: []byte(`{"task_id":"job"}`)}}}
	deps := &Deps{VideoWorkbench: store, Dispatch: dispatch, KeyModels: &mockKeyModels{rows: map[string][]KeyModelRow{"key_1": {{ModelID: "doubao-seedance-2-0-260128", Kind: KindVideo, ProviderCode: "volcengine"}}}}}
	mux, _ := newTestRoutes(deps)
	req := videoWorkbenchCreateRequest{SetID: set.ID, RequestID: "11111111-1111-4111-8111-111111111111", VideoWorkbenchInput: VideoWorkbenchInput{ModelID: "doubao-seedance-2-0-260128", PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "画面"}}, Params: VideoWorkbenchParams{Duration: 5, AspectRatio: "9:16", Resolution: "480p"}}}
	body, _ := json.Marshal(req)
	path := "/__aisys__/api/playground/videos/start"
	response := doJSON(mux, http.MethodPost, path, body)
	if response.Code != 200 || len(dispatch.calls) != 1 {
		t.Fatalf("dispatch: %d %s", response.Code, response.Body.String())
	}
	var receipt struct {
		Data videoWorkbenchGenerationDTO `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Data.Inputs.Params.AspectRatio != "16:9" || receipt.Data.Inputs.Params.Resolution != "720p" {
		t.Fatalf("snapshot: %+v", receipt.Data.Inputs.Params)
	}
	changed := &VideoWorkbenchGenerationSettings{AspectRatio: "1:1", Resolution: "480p"}
	if _, err := store.UpdateSet(context.Background(), "sys_user_1", set.ID, VideoWorkbenchSetPatch{GenerationSettings: changed}); err != nil {
		t.Fatal(err)
	}
	replay := doJSON(mux, http.MethodPost, path, body)
	if replay.Code != 200 || len(dispatch.calls) != 1 {
		t.Fatalf("replay: %d %s", replay.Code, replay.Body.String())
	}
	if err := json.Unmarshal(replay.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Data.Inputs.Params.AspectRatio != "16:9" {
		t.Fatalf("replay changed snapshot: %+v", receipt.Data.Inputs.Params)
	}
	detail := doJSON(mux, http.MethodGet, "/__aisys__/api/playground/videos/sets/"+set.ID, nil)
	var view struct {
		Data struct {
			Shots []struct {
				Draft       VideoWorkbenchInput           `json:"draftInput"`
				Generations []videoWorkbenchGenerationDTO `json:"generations"`
			} `json:"shots"`
		} `json:"data"`
	}
	if detail.Code != 200 {
		t.Fatalf("detail: %d %s", detail.Code, detail.Body.String())
	}
	if err := json.Unmarshal(detail.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Data.Shots) != 1 || view.Data.Shots[0].Draft.Params.AspectRatio != "1:1" || len(view.Data.Shots[0].Generations) != 1 || view.Data.Shots[0].Generations[0].Inputs.Params.AspectRatio != "16:9" {
		t.Fatalf("detail: %+v", view.Data.Shots)
	}
}

func TestVideoWorkbenchSetFormatPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	ctx := context.Background()
	store := NewPGVideoWorkbenchStore(db)
	settings := &VideoWorkbenchGenerationSettings{AspectRatio: "16:9", Resolution: "720p"}
	set, err := store.CreateSet(ctx, "sys_user_1", "集", "简介", "剧本", "key_1", settings)
	if err != nil {
		t.Fatal(err)
	}
	input := VideoWorkbenchInput{APIKeyID: "key_1", Params: VideoWorkbenchParams{AspectRatio: "9:16", Resolution: "1080p"}}
	shot, err := store.CreateShot(ctx, "sys_user_1", set.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if shot.Input.Params.AspectRatio != "16:9" || shot.Input.Params.Resolution != "720p" {
		t.Fatalf("created draft: %+v", shot.Input.Params)
	}
	changed := &VideoWorkbenchGenerationSettings{AspectRatio: "1:1", Resolution: "480p"}
	if _, err := store.UpdateSet(ctx, "sys_user_1", set.ID, VideoWorkbenchSetPatch{GenerationSettings: changed}); err != nil {
		t.Fatal(err)
	}
	shot, err = store.UpdateShotDraft(ctx, "sys_user_1", shot.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if shot.Input.Params.AspectRatio != "1:1" || shot.Input.Params.Resolution != "480p" {
		t.Fatalf("updated draft: %+v", shot.Input.Params)
	}
	_, _, err = store.CreateAttempt(ctx, "sys_user_1", set.ID, shot.ID, "request", "hash", applyVideoWorkbenchSetFormat(input, settings), decodedImage{}, settings)
	if !errors.Is(err, ErrVideoWorkbenchSetChanged) {
		t.Fatalf("stale format: %v", err)
	}
}

func TestVideoWorkbenchAdaptiveSettingsBlockedPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE TABLE juhe_business.playground_video_storyboards (system_account_id text NOT NULL,set_id text NOT NULL,request_id text NOT NULL,request_hash text NOT NULL,status text NOT NULL,result_json jsonb NOT NULL DEFAULT '{}',error_message text NOT NULL DEFAULT '',created_at bigint NOT NULL,updated_at bigint NOT NULL,PRIMARY KEY(system_account_id,set_id,request_id))`); err != nil {
		t.Fatal(err)
	}
	store := NewPGVideoWorkbenchStore(db)
	fixed := &VideoWorkbenchGenerationSettings{AspectRatio: "16:9", Resolution: "720p"}
	set, err := store.CreateSet(ctx, "sys_user_1", "集", "简介", "剧本", "key_1", fixed)
	if err != nil {
		t.Fatal(err)
	}
	input := VideoWorkbenchInput{APIKeyID: "key_1", Params: VideoWorkbenchParams{AspectRatio: "16:9", Resolution: "720p"}}
	shot, err := store.CreateShot(ctx, "sys_user_1", set.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	adaptive := &VideoWorkbenchGenerationSettings{AspectRatio: "adaptive", Resolution: "720p"}
	if _, err := store.UpdateSet(ctx, "sys_user_1", set.ID, VideoWorkbenchSetPatch{GenerationSettings: adaptive}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateShot(ctx, "sys_user_1", set.ID, input); !errors.Is(err, ErrVideoWorkbenchAdaptiveSet) {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.UpdateShotDraft(ctx, "sys_user_1", shot.ID, input); !errors.Is(err, ErrVideoWorkbenchAdaptiveSet) {
		t.Fatalf("update: %v", err)
	}
	if _, _, err := store.CreateAttempt(ctx, "sys_user_1", set.ID, shot.ID, "new", "hash", input, decodedImage{}, adaptive); !errors.Is(err, ErrVideoWorkbenchAdaptiveSet) {
		t.Fatalf("attempt: %v", err)
	}
	dispatch := &mockDispatch{}
	mux, _ := newTestRoutes(&Deps{VideoWorkbench: store, Dispatch: dispatch})
	response := doJSON(mux, http.MethodPost, "/__aisys__/api/playground/videos/sets/"+set.ID+"/storyboard", []byte(`{"requestId":"11111111-1111-4111-8111-111111111111"}`))
	if response.Code != 409 || len(dispatch.calls) != 0 {
		t.Fatalf("storyboard: %d %s", response.Code, response.Body.String())
	}
	if _, err := store.GetSet(ctx, "sys_user_1", set.ID); err != nil {
		t.Fatalf("read: %v", err)
	}
	if _, err := store.UpdateSet(ctx, "sys_user_1", set.ID, VideoWorkbenchSetPatch{GenerationSettings: fixed}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateShotDraft(ctx, "sys_user_1", shot.ID, input); err != nil {
		t.Fatalf("after repair: %v", err)
	}
}

func TestVideoWorkbenchPendingVersionsPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	ctx := context.Background()
	store := NewPGVideoWorkbenchStore(db)
	set, err := store.CreateSet(ctx, "sys_user_1", "集", "简介", "剧本", "key_1")
	if err != nil {
		t.Fatal(err)
	}
	input := VideoWorkbenchInput{APIKeyID: "key_1", ModelID: "model", Params: VideoWorkbenchParams{Duration: 5, AspectRatio: "16:9", Resolution: "720p"}}
	shot, err := store.CreateShot(ctx, "sys_user_1", set.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(shot.Generations) != 1 || shot.Generations[0].Status != "pending" || shot.PreferredGenerationID != shot.Generations[0].ID {
		t.Fatalf("v1: %+v", shot)
	}
	mux, _ := newTestRoutes(&Deps{VideoWorkbench: store})
	versionBody := []byte(`{"requestId":"22222222-2222-4222-8222-222222222222","modelId":"model","apiKeyId":"key_1","params":{"duration":5,"aspectRatio":"16:9","resolution":"720p"},"promptParts":[]}`)
	response := doJSON(mux, http.MethodPost, "/__aisys__/api/playground/videos/shots/"+shot.ID+"/versions", versionBody)
	if response.Code != 200 {
		t.Fatalf("save version HTTP: %d %s", response.Code, response.Body.String())
	}
	version, err := store.CreateVideoVersion(ctx, "sys_user_1", shot.ID, "save", "savehash", input)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := store.CreateVideoVersion(ctx, "sys_user_1", shot.ID, "save", "savehash", input)
	if err != nil || replay.ID != version.ID || version.AttemptNo != 3 {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	if _, err = store.CreateVideoVersion(ctx, "sys_user_1", shot.ID, "save", "other", input); !errors.Is(err, ErrVideoWorkbenchIdempotencyConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if err = store.SetPreferredGeneration(ctx, "sys_user_1", shot.ID, shot.Generations[0].ID); err != nil {
		t.Fatal(err)
	}
	started, created, err := store.createAttempt(ctx, "sys_user_1", set.ID, shot.ID, "send", "sendhash", input, decodedImage{}, version.ID)
	if err != nil || !created || started.ID != version.ID || started.AttemptNo != 3 {
		t.Fatalf("start: %+v %v %v", started, created, err)
	}
	if _, _, err = store.createAttempt(ctx, "sys_user_1", set.ID, shot.ID, "send2", "sendhash2", input, decodedImage{}, shot.Generations[0].ID); !errors.Is(err, ErrVideoWorkbenchInUse) {
		t.Fatalf("active: %v", err)
	}
	repeat, created, err := store.createAttempt(ctx, "sys_user_1", set.ID, shot.ID, "send", "sendhash", input, decodedImage{}, version.ID)
	if err != nil || created || repeat.ID != version.ID {
		t.Fatalf("send replay: %+v %v %v", repeat, created, err)
	}
}

func TestVideoWorkbenchDeleteVersionPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	ctx := context.Background()
	store := NewPGVideoWorkbenchStore(db)
	set, err := store.CreateSet(ctx, "sys_user_1", "集", "简介", "剧本", "key_1")
	if err != nil {
		t.Fatal(err)
	}
	input := VideoWorkbenchInput{APIKeyID: "key_1", ModelID: "model", Params: VideoWorkbenchParams{Duration: 5, AspectRatio: "16:9", Resolution: "720p"}}
	shot, err := store.CreateShot(ctx, "sys_user_1", set.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	v1 := shot.Generations[0]
	if err := store.DeleteVideoVersion(ctx, "sys_user_1", v1.ID); !errors.Is(err, ErrVideoWorkbenchLastVersion) {
		t.Fatalf("last version: %v", err)
	}
	v2, err := store.CreateVideoVersion(ctx, "sys_user_1", shot.ID, "req2", "hash2", input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE juhe_business.playground_video_generations SET status='running' WHERE id=$1`, v2.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteVideoVersion(ctx, "sys_user_1", v2.ID); !errors.Is(err, ErrVideoWorkbenchVersionActive) {
		t.Fatalf("active: %v", err)
	}
	if _, err := db.Exec(`UPDATE juhe_business.playground_video_generations SET status='completed' WHERE id=$1`, v2.ID); err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateShot(ctx, "sys_user_1", set.ID, VideoWorkbenchInput{Inputs: VideoWorkbenchMedia{FirstFrame: &VideoWorkbenchFirstFrame{Source: "generation_last_frame", SourceGenerationID: v2.ID}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteVideoVersion(ctx, "sys_user_1", v2.ID); !errors.Is(err, ErrVideoWorkbenchGenerationInUse) {
		t.Fatalf("referenced: %v", err)
	}
	if err := store.DeleteShot(ctx, "sys_user_1", other.ID); err != nil {
		t.Fatal(err)
	}
	mux, _ := newTestRoutes(&Deps{VideoWorkbench: store})
	if got := doJSON(mux, http.MethodDelete, "/__aisys__/api/playground/videos/generations/"+v2.ID, nil); got.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", got.Code, got.Body.String())
	}
	updated, err := store.GetSet(ctx, "sys_user_1", set.ID)
	if err != nil || len(updated.Shots) != 1 || len(updated.Shots[0].Generations) != 1 || updated.Shots[0].PreferredGenerationID != v1.ID || updated.Shots[0].LatestGenerationID != v1.ID {
		t.Fatalf("fallback: %+v %v", updated, err)
	}
	if _, err := store.GetGeneration(ctx, "sys_user_1", v2.ID); !errors.Is(err, ErrVideoWorkbenchNotFound) {
		t.Fatalf("deleted lookup: %v", err)
	}
	if _, err := store.CreateVideoVersion(ctx, "sys_user_1", shot.ID, "req2", "hash2", input); !errors.Is(err, ErrVideoWorkbenchTargetDeleted) {
		t.Fatalf("deleted replay: %v", err)
	}
	v3, err := store.CreateVideoVersion(ctx, "sys_user_1", shot.ID, "req3", "hash3", input)
	if err != nil || v3.AttemptNo != 3 {
		t.Fatalf("version number: %+v %v", v3, err)
	}
	if err := store.DeleteVideoVersion(ctx, "sys_user_1", v1.ID); err != nil {
		t.Fatalf("delete duplicate draft version: %v", err)
	}
	var synced bool
	if err := db.QueryRow(`SELECT s.draft_input=g.request_snapshot_json FROM juhe_business.playground_video_shots s JOIN juhe_business.playground_video_generations g ON g.system_account_id=s.system_account_id AND g.id=s.preferred_generation_id WHERE s.id=$1`, shot.ID).Scan(&synced); err != nil || !synced {
		t.Fatalf("draft sync: %v %v", synced, err)
	}
}

func TestVideoWorkbenchShotTitlesAndFixedOrderPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	ctx := context.Background()
	store := NewPGVideoWorkbenchStore(db)
	set, err := store.CreateSet(ctx, "sys_user_1", "集", "简介", "剧本", "key_1")
	if err != nil {
		t.Fatal(err)
	}
	mux, _ := newTestRoutes(&Deps{VideoWorkbench: store})
	base := "/__aisys__/api/playground/videos"
	created := doJSON(mux, http.MethodPost, base+"/sets/"+set.ID+"/shots", []byte(`{"title":"开场","modelId":"model"}`))
	if created.Code != 200 {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	var reply struct {
		Data struct{ ShotID, Title string } `json:"data"`
	}
	if err = json.Unmarshal(created.Body.Bytes(), &reply); err != nil || reply.Data.Title != "开场" {
		t.Fatalf("create response: %+v %v", reply, err)
	}
	path := base + "/shots/" + reply.Data.ShotID + "/versions"
	body := []byte(`{"requestId":"22222222-2222-4222-8222-222222222222","title":"新标题","modelId":"model"}`)
	res := doJSON(mux, http.MethodPost, path, body)
	if res.Code != 200 {
		t.Fatalf("version: %d %s", res.Code, res.Body.String())
	}
	res = doJSON(mux, http.MethodPost, path, body)
	if res.Code != 200 {
		t.Fatalf("replay: %d %s", res.Code, res.Body.String())
	}
	changed := doJSON(mux, http.MethodPost, path, []byte(`{"requestId":"22222222-2222-4222-8222-222222222222","title":"别名","modelId":"model"}`))
	if changed.Code != 409 {
		t.Fatalf("title conflict: %d %s", changed.Code, changed.Body.String())
	}
	got, err := store.GetSet(ctx, "sys_user_1", set.ID)
	if err != nil || len(got.Shots) != 1 || got.Shots[0].Title != "新标题" {
		t.Fatalf("title: %+v %v", got, err)
	}
	invalid := doJSON(mux, http.MethodPost, base+"/sets/"+set.ID+"/shots", []byte(`{"title":" "}`))
	if invalid.Code != 400 {
		t.Fatalf("blank: %d", invalid.Code)
	}
	reorder := doJSON(mux, http.MethodPatch, base+"/sets/"+set.ID, []byte(`{"shotIds":[]}`))
	if reorder.Code != 400 {
		t.Fatalf("reorder: %d %s", reorder.Code, reorder.Body.String())
	}
}

func TestVideoWorkbenchSaveVersionSyncsShotDraftPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	ctx := context.Background()
	store := NewPGVideoWorkbenchStore(db)
	assets := NewPGVideoWorkbenchAssetStore(db)
	set, err := store.CreateSet(ctx, "sys_user_1", "集", "简介", "剧本", "key_1")
	if err != nil {
		t.Fatal(err)
	}
	oldAsset, err := assets.UploadVideoWorkbenchAsset(ctx, "sys_user_1", set.ID, "旧角色", "初始拆镜使用的角色图", "old.png", "image/png", pngOnePixel)
	if err != nil {
		t.Fatal(err)
	}
	newAsset, err := assets.UploadVideoWorkbenchAsset(ctx, "sys_user_1", set.ID, "新角色", "后续版本替换的角色图", "new.png", "image/png", pngOnePixel)
	if err != nil {
		t.Fatal(err)
	}
	input := func(assetID string) VideoWorkbenchInput {
		return VideoWorkbenchInput{
			APIKeyID:    "key_1",
			ModelID:     "model",
			PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "画面"}, {Type: "asset", AssetID: assetID}},
			Params:      VideoWorkbenchParams{Duration: 5, AspectRatio: "16:9", Resolution: "720p"},
			Inputs:      VideoWorkbenchMedia{ReferenceAssetIDs: []string{assetID}},
		}
	}
	shot, err := store.CreateShot(ctx, "sys_user_1", set.ID, input(oldAsset.ID))
	if err != nil {
		t.Fatal(err)
	}
	v2, err := store.CreateVideoVersion(ctx, "sys_user_1", shot.ID, "req-v2", "hash-v2", input(newAsset.ID))
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.GetSet(ctx, "sys_user_1", set.ID)
	if err != nil || len(saved.Shots) != 1 {
		t.Fatalf("get set: %+v %v", saved, err)
	}
	if draft := saved.Shots[0].Input; !reflect.DeepEqual(draft, v2.Input) {
		t.Fatalf("draft did not match the saved version input: %+v != %+v", draft, v2.Input)
	}
	if draft := saved.Shots[0].Input; !videoWorkbenchInputReferencesAsset(draft, newAsset.ID) || videoWorkbenchInputReferencesAsset(draft, oldAsset.ID) {
		t.Fatalf("draft did not follow the saved version: %+v", draft)
	}
	if err := store.DeleteVideoVersion(ctx, "sys_user_1", shot.Generations[0].ID); err != nil {
		t.Fatalf("delete initial version: %v", err)
	}
	if err := assets.DeleteVideoWorkbenchAsset(ctx, "sys_user_1", set.ID, oldAsset.ID); err != nil {
		t.Fatalf("asset referenced only by the superseded draft should be deletable: %v", err)
	}
	var inUse *videoWorkbenchAssetInUseError
	if err := assets.DeleteVideoWorkbenchAsset(ctx, "sys_user_1", set.ID, newAsset.ID); !errors.As(err, &inUse) {
		t.Fatalf("asset referenced by the current draft and version should stay protected: %v", err)
	}
	thirdAsset, err := assets.UploadVideoWorkbenchAsset(ctx, "sys_user_1", set.ID, "第三角色", "回放前手动更新的草稿素材", "third.png", "image/png", pngOnePixel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateShotDraft(ctx, "sys_user_1", shot.ID, input(thirdAsset.ID)); err != nil {
		t.Fatal(err)
	}
	replayed, err := store.CreateVideoVersion(ctx, "sys_user_1", shot.ID, "req-v2", "hash-v2", input(newAsset.ID))
	if err != nil || replayed.ID != v2.ID {
		t.Fatalf("idempotent replay: %+v %v", replayed, err)
	}
	afterReplay, err := store.GetSet(ctx, "sys_user_1", set.ID)
	if err != nil || len(afterReplay.Shots) != 1 {
		t.Fatalf("get set after replay: %+v %v", afterReplay, err)
	}
	if draft := afterReplay.Shots[0].Input; !videoWorkbenchInputReferencesAsset(draft, thirdAsset.ID) || videoWorkbenchInputReferencesAsset(draft, newAsset.ID) {
		t.Fatalf("idempotent replay overwrote the newer draft: %+v", draft)
	}
}

func TestVideoWorkbenchDeleteStartedVersionRollsBackDraftPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	ctx := context.Background()
	store := NewPGVideoWorkbenchStore(db)
	assets := NewPGVideoWorkbenchAssetStore(db)
	set, err := store.CreateSet(ctx, "sys_user_1", "集", "简介", "剧本", "key_1")
	if err != nil {
		t.Fatal(err)
	}
	oldAsset, err := assets.UploadVideoWorkbenchAsset(ctx, "sys_user_1", set.ID, "旧角色", "初始拆镜使用的角色图", "old.png", "image/png", pngOnePixel)
	if err != nil {
		t.Fatal(err)
	}
	newAsset, err := assets.UploadVideoWorkbenchAsset(ctx, "sys_user_1", set.ID, "新角色", "已启动版本替换的角色图", "new.png", "image/png", pngOnePixel)
	if err != nil {
		t.Fatal(err)
	}
	input := func(assetID string) VideoWorkbenchInput {
		return VideoWorkbenchInput{
			APIKeyID:    "key_1",
			ModelID:     "model",
			PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "画面"}, {Type: "asset", AssetID: assetID}},
			Params:      VideoWorkbenchParams{Duration: 5, AspectRatio: "16:9", Resolution: "720p"},
			Inputs:      VideoWorkbenchMedia{ReferenceAssetIDs: []string{assetID}},
		}
	}
	shot, err := store.CreateShot(ctx, "sys_user_1", set.ID, input(oldAsset.ID))
	if err != nil {
		t.Fatal(err)
	}
	v1 := shot.Generations[0]
	v2, err := store.CreateVideoVersion(ctx, "sys_user_1", shot.ID, "req-v2", "hash-v2", input(newAsset.ID))
	if err != nil {
		t.Fatal(err)
	}
	// 启动 v2：generate 链路富化快照（HTTP 层按模型能力补 returnLastFrame，
	// createAttempt 落库前补 assetSnapshots），草稿 JSON 与版本快照不再全等。
	startInput := input(newAsset.ID)
	startInput.Params.ReturnLastFrame = true
	started, created, err := store.createAttempt(ctx, "sys_user_1", set.ID, shot.ID, "send", "sendhash", startInput, decodedImage{}, v2.ID)
	if err != nil || !created || started.ID != v2.ID {
		t.Fatalf("start: %+v %v %v", started, created, err)
	}
	if len(started.Input.AssetSnapshots) == 0 {
		t.Fatalf("started snapshot should carry asset snapshots: %+v", started.Input)
	}
	var draftEqualsSnapshot bool
	if err := db.QueryRow(`SELECT s.draft_input=g.request_snapshot_json FROM juhe_business.playground_video_shots s JOIN juhe_business.playground_video_generations g ON g.system_account_id=s.system_account_id AND g.id=s.preferred_generation_id WHERE s.id=$1`, shot.ID).Scan(&draftEqualsSnapshot); err != nil {
		t.Fatal(err)
	}
	if draftEqualsSnapshot {
		t.Fatal("precondition: the enriched snapshot must no longer equal the draft JSON")
	}
	if _, err := db.Exec(`UPDATE juhe_business.playground_video_generations SET status='completed' WHERE id=$1`, v2.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteVideoVersion(ctx, "sys_user_1", v2.ID); err != nil {
		t.Fatalf("delete started version: %v", err)
	}
	updated, err := store.GetSet(ctx, "sys_user_1", set.ID)
	if err != nil || len(updated.Shots) != 1 || updated.Shots[0].PreferredGenerationID != v1.ID || updated.Shots[0].LatestGenerationID != v1.ID {
		t.Fatalf("fallback: %+v %v", updated, err)
	}
	if draft := updated.Shots[0].Input; !videoWorkbenchInputReferencesAsset(draft, oldAsset.ID) || videoWorkbenchInputReferencesAsset(draft, newAsset.ID) {
		t.Fatalf("draft must roll back to the fallback version input: %+v", draft)
	}
	var synced bool
	if err := db.QueryRow(`SELECT s.draft_input=g.request_snapshot_json FROM juhe_business.playground_video_shots s JOIN juhe_business.playground_video_generations g ON g.system_account_id=s.system_account_id AND g.id=s.preferred_generation_id WHERE s.id=$1`, shot.ID).Scan(&synced); err != nil || !synced {
		t.Fatalf("draft sync: %v %v", synced, err)
	}
	// 修复价值：只被已启动且被删版本使用的素材不再被不可见草稿占用。
	if err := assets.DeleteVideoWorkbenchAsset(ctx, "sys_user_1", set.ID, newAsset.ID); err != nil {
		t.Fatalf("asset referenced only by the deleted started version should be deletable after rollback: %v", err)
	}

	// 负向：用户手改草稿后删除已启动版本，草稿保持独立编辑态不回退。
	fourthAsset, err := assets.UploadVideoWorkbenchAsset(ctx, "sys_user_1", set.ID, "第四角色", "下一个已启动版本的角色图", "fourth.png", "image/png", pngOnePixel)
	if err != nil {
		t.Fatal(err)
	}
	v3, err := store.CreateVideoVersion(ctx, "sys_user_1", shot.ID, "req-v3", "hash-v3", input(fourthAsset.ID))
	if err != nil {
		t.Fatal(err)
	}
	v3Start := input(fourthAsset.ID)
	v3Start.Params.ReturnLastFrame = true
	if _, _, err = store.createAttempt(ctx, "sys_user_1", set.ID, shot.ID, "send3", "sendhash3", v3Start, decodedImage{}, v3.ID); err != nil {
		t.Fatal(err)
	}
	mutated := input(oldAsset.ID)
	mutated.PromptParts[0].Text = "手动编辑后的画面"
	if _, err := store.UpdateShotDraft(ctx, "sys_user_1", shot.ID, mutated); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE juhe_business.playground_video_generations SET status='completed' WHERE id=$1`, v3.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteVideoVersion(ctx, "sys_user_1", v3.ID); err != nil {
		t.Fatalf("delete started version with edited draft: %v", err)
	}
	afterEdit, err := store.GetSet(ctx, "sys_user_1", set.ID)
	if err != nil {
		t.Fatal(err)
	}
	if draft := afterEdit.Shots[0].Input; len(draft.PromptParts) == 0 || draft.PromptParts[0].Text != "手动编辑后的画面" {
		t.Fatalf("manually edited draft must not roll back: %+v", draft)
	}
}
