package playground

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type storyboardRecordingDispatch struct {
	calls  int
	marked bool
	body   []byte
}

func TestStoryboardChatBodyOmitsLegacyTargetDuration(t *testing.T) {
	body := buildStoryboardChatBody("chat", "video", VideoWorkbenchParams{}, storyboardDurationPlan{Min: 4, Max: 15, TargetTotalDuration: 30}, storyboardSnapshot{Script: "故事"})
	var payload struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || len(payload.Messages) != 2 {
		t.Fatalf("invalid body: %s, %v", body, err)
	}
	var input struct {
		DurationPlan map[string]int `json:"durationPlan"`
	}
	if err := json.Unmarshal([]byte(payload.Messages[1].Content), &input); err != nil {
		t.Fatal(err)
	}
	if len(input.DurationPlan) != 2 || input.DurationPlan["min"] != 4 || input.DurationPlan["max"] != 15 {
		t.Fatalf("unexpected duration plan: %#v", input.DurationPlan)
	}
	if strings.Contains(payload.Messages[0].Content, "整片目标时长") {
		t.Fatal("legacy target duration remains in system prompt")
	}
}

func TestStoryboardDurationPlanIgnoresLegacyTarget(t *testing.T) {
	model := videoWorkbenchModel{MinDuration: 4, MaxDuration: 15}
	for _, target := range []int{-1, 30, 601} {
		plan, err := storyboardDurationPlanOf(storyboardRequest{DurationMin: 4, DurationMax: 15, TargetTotalDuration: target}, model)
		if err != nil || plan.Min != 4 || plan.Max != 15 || plan.TargetTotalDuration != 0 {
			t.Fatalf("legacy target %d affected new plan: %+v, %v", target, plan, err)
		}
	}
	settings := VideoWorkbenchGenerationSettings{DurationMin: 4, DurationMax: 15, TargetTotalDuration: 30}
	if req := settings.storyboardRequest("id", 5); req.TargetTotalDuration != 0 {
		t.Fatalf("saved legacy target affected request: %+v", req)
	}
}

func (d *storyboardRecordingDispatch) Dispatch(ctx context.Context, req DispatchRequest) (*DispatchResponse, error) {
	d.calls++
	d.marked = IsWorkbenchStoryboard(ctx) && req.Path == "/v1/chat/completions"
	d.body = req.Body
	content := `{"shots":[{"title":"镜头","scriptExcerpt":"开场","visualDescription":"画面中角色[[asset:asset]]走入","duration":7,"aspectRatio":"16:9","resolution":"720p","referenceAudioAssetIds":["offline"]}]}`
	body, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
	return &DispatchResponse{Status: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
}

func TestStoryboardHTTPAtomicAcceptAndReplayPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	ctx := context.Background()
	statements := []string{
		`CREATE TABLE juhe_business.playground_video_storyboards (system_account_id text NOT NULL,set_id text NOT NULL,request_id text NOT NULL,request_hash text NOT NULL,status text NOT NULL,result_json jsonb NOT NULL DEFAULT '{}',error_message text NOT NULL DEFAULT '',created_at bigint NOT NULL,updated_at bigint NOT NULL,PRIMARY KEY(system_account_id,set_id,request_id),FOREIGN KEY(system_account_id,set_id) REFERENCES juhe_business.playground_video_sets(system_account_id,id) ON DELETE CASCADE)`,
		`INSERT INTO juhe_business.playground_video_sets(system_account_id,id,name,brief,script,api_key_id,created_at,updated_at) VALUES('sys_user_1','set','标题','简介','剧本','key_1',1,1)`,
		`INSERT INTO juhe_business.playground_video_assets(system_account_id,id,set_id,category,label,description,mime_type,data,byte_size,checksum,duration_ms,created_at) VALUES('sys_user_1','asset','set','image','图片','图片描述','image/png','x',1,'sum',0,1)`,
		`INSERT INTO juhe_business.playground_video_assets(system_account_id,id,set_id,category,label,description,mime_type,data,byte_size,checksum,duration_ms,created_at) VALUES('sys_user_1','offline','set','audio','音频','参考音频','audio/wav','x',1,'sum2',5000,2)`,
		`INSERT INTO juhe_business.playground_video_assets(system_account_id,id,set_id,category,label,description,mime_type,data,byte_size,checksum,duration_ms,created_at) VALUES('sys_user_1','short','set','audio','语音','短语音','audio/wav','x',1,'sum3',1675,3),('sys_user_1','long','set','audio','雨声','长音轨','audio/wav','x',1,'sum4',30000,4)`,
	}
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	dispatch := &storyboardRecordingDispatch{}
	deps := &Deps{VideoWorkbench: NewPGVideoWorkbenchStore(db), Dispatch: dispatch, KeyModels: &mockKeyModels{rows: map[string][]KeyModelRow{"key_1": {
		{ModelID: "chat", Kind: KindChat, ChatCompletions: true},
		{ModelID: "doubao-seedance-2-0-260128", Kind: KindVideo, ProviderCode: "volcengine"},
	}}}}
	mux, _ := newTestRoutes(deps)
	const path = "/__aisys__/api/playground/videos/sets/set/storyboard"
	const requestID = "11111111-1111-4111-8111-111111111111"
	request := []byte(`{"requestId":"` + requestID + `","textModelId":"chat","videoModelId":"doubao-seedance-2-0-260128","videoParams":{"duration":10,"aspectRatio":"16:9","resolution":"720p","audio":true,"returnLastFrame":false},"durationMin":4,"durationMax":15,"targetTotalDuration":30}`)
	for _, invalid := range []string{
		`{"requestId":"` + requestID + `","textModelId":"chat"}`,
		`{"requestId":"` + requestID + `","textModelId":"chat","videoModelId":"doubao-seedance-2-0-260128"}`,
		`{"requestId":"` + requestID + `","textModelId":"chat","videoModelId":"missing","videoParams":{"duration":10,"aspectRatio":"16:9","resolution":"720p"}}`,
		`{"requestId":"` + requestID + `","textModelId":"chat","videoModelId":"doubao-seedance-2-0-260128","videoParams":{"duration":99,"aspectRatio":"16:9","resolution":"720p"}}`,
	} {
		res := doJSON(mux, http.MethodPost, path, []byte(invalid))
		if res.Code == 200 || dispatch.calls != 0 {
			t.Fatalf("invalid request: %d %s calls=%d", res.Code, res.Body.String(), dispatch.calls)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE juhe_business.playground_video_sets SET brief='' WHERE id='set'`); err != nil {
		t.Fatal(err)
	}
	incomplete := doJSON(mux, http.MethodPost, path, request)
	if incomplete.Code != 409 || dispatch.calls != 0 {
		t.Fatalf("incomplete: %d %s calls=%d", incomplete.Code, incomplete.Body.String(), dispatch.calls)
	}
	if _, err := db.ExecContext(ctx, `UPDATE juhe_business.playground_video_sets SET brief='简介' WHERE id='set'`); err != nil {
		t.Fatal(err)
	}
	created := doJSON(mux, http.MethodPost, path, request)
	if created.Code != 200 || dispatch.calls != 1 || !dispatch.marked {
		t.Fatalf("create: %d %s calls=%d marked=%v", created.Code, created.Body.String(), dispatch.calls, dispatch.marked)
	}
	var envelope struct {
		Data storyboardResponse `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &envelope); err != nil || envelope.Data.Status != "ready" || len(envelope.Data.Shots) != 1 {
		t.Fatalf("preview: %+v, %v", envelope, err)
	}
	if input := envelope.Data.Shots[0].Input; input.ModelID != "doubao-seedance-2-0-260128" || input.Params.Duration != 7 || input.Params.Audio == nil || !*input.Params.Audio || len(input.Inputs.ReferenceAudioAssetIDs) != 1 || len(input.PromptParts) != 3 || input.PromptParts[1].AssetID != "asset" {
		t.Fatalf("candidate: %+v", input)
	}
	if envelope.Data.VideoModelID != "doubao-seedance-2-0-260128" || envelope.Data.VideoParams == nil || envelope.Data.VideoParams.Duration != 10 {
		t.Fatalf("batch metadata: %+v", envelope.Data)
	}
	if !strings.Contains(string(dispatch.body), `videoModelId`) || !strings.Contains(string(dispatch.body), `videoParams`) || !strings.Contains(string(dispatch.body), `[[asset:`) || !strings.Contains(string(dispatch.body), `referenceAudioAssetIds`) {
		t.Fatalf("unexpected split prompt: %s", dispatch.body)
	}
	var prompt struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	var promptInput struct {
		VideoModelID string               `json:"videoModelId"`
		VideoParams  VideoWorkbenchParams `json:"videoParams"`
	}
	if json.Unmarshal(dispatch.body, &prompt) != nil || len(prompt.Messages) != 2 || json.Unmarshal([]byte(prompt.Messages[1].Content), &promptInput) != nil || promptInput.VideoModelID != envelope.Data.VideoModelID || promptInput.VideoParams.Duration != 10 || promptInput.VideoParams.Audio == nil || !*promptInput.VideoParams.Audio {
		t.Fatalf("prompt batch configuration: %s", dispatch.body)
	}
	replayed := doJSON(mux, http.MethodPost, path, request)
	if replayed.Code != 200 || dispatch.calls != 1 {
		t.Fatalf("replay: %d %s calls=%d", replayed.Code, replayed.Body.String(), dispatch.calls)
	}
	changed := []byte(strings.Replace(string(request), `"duration":10`, `"duration":11`, 1))
	if res := doJSON(mux, http.MethodPost, path, changed); res.Code != 409 || dispatch.calls != 1 {
		t.Fatalf("changed batch replay: %d %s", res.Code, res.Body.String())
	}
	bad := append([]storyboardShot{}, envelope.Data.Shots...)
	bad = append(bad, envelope.Data.Shots[0])
	bad[1].Input.Params.Duration = 16
	body, _ := json.Marshal(storyboardAcceptRequest{Shots: bad})
	res := doJSON(mux, http.MethodPost, path+"/"+requestID+"/accept", body)
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.playground_video_shots`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if res.Code != 400 || count != 0 {
		t.Fatalf("atomic reject: %d %s count=%d", res.Code, res.Body.String(), count)
	}
	for _, change := range []func(*storyboardShot){
		func(shot *storyboardShot) { shot.Input.ModelID = "other" },
		func(shot *storyboardShot) { value := false; shot.Input.Params.Audio = &value },
		func(shot *storyboardShot) { shot.Input.Inputs.ReferenceAudioAssetIDs = []string{"short"} },
		func(shot *storyboardShot) { shot.Input.Inputs.ReferenceAudioAssetIDs = []string{"long"} },
	} {
		altered := envelope.Data.Shots[0]
		change(&altered)
		body, _ := json.Marshal(storyboardAcceptRequest{Shots: []storyboardShot{altered}})
		res := doJSON(mux, http.MethodPost, path+"/"+requestID+"/accept", body)
		if res.Code != 400 {
			t.Fatalf("batch configuration tampering: %d %s", res.Code, res.Body.String())
		}
	}
	withFirstFrame := envelope.Data.Shots[0]
	withFirstFrame.Input.PromptParts = []VideoWorkbenchPromptPart{{Type: "text", Text: "镜头画面"}}
	withFirstFrame.Input.Inputs.ReferenceAssetIDs = nil
	withFirstFrame.Input.Inputs.ReferenceAudioAssetIDs = nil
	withFirstFrame.Input.Inputs.FirstFrame = &VideoWorkbenchFirstFrame{Source: "asset", AssetID: "asset"}
	body, _ = json.Marshal(storyboardAcceptRequest{Shots: []storyboardShot{envelope.Data.Shots[0], withFirstFrame}})
	res = doJSON(mux, http.MethodPost, path+"/"+requestID+"/accept", body)
	if res.Code != 200 {
		t.Fatalf("accept: %d %s", res.Code, res.Body.String())
	}
	var saved string
	if err := db.QueryRowContext(ctx, `SELECT draft_input::text FROM juhe_business.playground_video_shots ORDER BY sort_index LIMIT 1`).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	var savedInput VideoWorkbenchInput
	if json.Unmarshal([]byte(saved), &savedInput) != nil || savedInput.ModelID != "doubao-seedance-2-0-260128" || savedInput.Params.Duration != 7 || len(savedInput.Inputs.ReferenceAudioAssetIDs) != 1 {
		t.Fatalf("saved input: %s", saved)
	}
	if err := db.QueryRowContext(ctx, `SELECT draft_input::text FROM juhe_business.playground_video_shots ORDER BY sort_index OFFSET 1 LIMIT 1`).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	savedInput = VideoWorkbenchInput{}
	if json.Unmarshal([]byte(saved), &savedInput) != nil || savedInput.Inputs.FirstFrame == nil || savedInput.Inputs.FirstFrame.AssetID != "asset" || len(savedInput.Inputs.ReferenceAudioAssetIDs) != 0 {
		t.Fatalf("saved first frame without reference audio: %s", saved)
	}
	first := res.Body.String()
	res = doJSON(mux, http.MethodPost, path+"/"+requestID+"/accept", body)
	if res.Code != 200 || res.Body.String() != first || dispatch.calls != 1 {
		t.Fatalf("accept replay: %d %s", res.Code, res.Body.String())
	}
	res = doJSON(mux, http.MethodGet, path+"/"+requestID, nil)
	var accepted struct {
		Data storyboardResponse `json:"data"`
	}
	if json.Unmarshal(res.Body.Bytes(), &accepted) != nil || res.Code != 200 || accepted.Data.Status != "accepted" || accepted.Data.VideoModelID != envelope.Data.VideoModelID || accepted.Data.VideoParams == nil || accepted.Data.VideoParams.Duration != 10 {
		t.Fatalf("accepted batch recovery: %d %s", res.Code, res.Body.String())
	}

	const staleID = "22222222-2222-4222-8222-222222222222"
	intent := storyboardIntentHash(storyboardRequest{TextModelID: "chat"})
	old := time.Now().Add(-storyboardDispatchTimeout - storyboardRecoveryCushion - time.Second).UnixMilli()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.playground_video_storyboards (system_account_id,set_id,request_id,request_hash,status,created_at,updated_at) VALUES ('sys_user_1','set',$1,$2,'running',$3,$3)`, staleID, intent, old); err != nil {
		t.Fatal(err)
	}
	res = doJSON(mux, http.MethodGet, path+"/"+staleID, nil)
	var recovered struct {
		Data storyboardResponse `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &recovered); err != nil || res.Code != 200 || recovered.Data.Status != "failed" || recovered.Data.Message != storyboardInterruptedMessage {
		t.Fatalf("recovery: %d %s %v", res.Code, res.Body.String(), err)
	}
	staleRequest := []byte(`{"requestId":"` + staleID + `","textModelId":"chat"}`)
	res = doJSON(mux, http.MethodPost, path, staleRequest)
	if res.Code != 200 || dispatch.calls != 1 || !strings.Contains(res.Body.String(), `"status":"failed"`) {
		t.Fatalf("stale replay: %d %s calls=%d", res.Code, res.Body.String(), dispatch.calls)
	}
	if err := deps.VideoWorkbench.finishStoryboard(ctx, "sys_user_1", "set", staleID, "ready", nil, ""); !errors.Is(err, ErrVideoWorkbenchStoryboardState) {
		t.Fatalf("late completion = %v", err)
	}
	const freshID = "33333333-3333-4333-8333-333333333333"
	now := time.Now().UnixMilli()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.playground_video_storyboards (system_account_id,set_id,request_id,request_hash,status,created_at,updated_at) VALUES ('sys_user_1','set',$1,$2,'running',$3,$3)`, freshID, intent, now); err != nil {
		t.Fatal(err)
	}
	res = doJSON(mux, http.MethodGet, path+"/"+freshID, nil)
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"status":"running"`) {
		t.Fatalf("fresh request: %d %s", res.Code, res.Body.String())
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := deps.VideoWorkbench.finishStoryboard(cancelled, "sys_user_1", "set", freshID, "failed", nil, "保存成功"); err != nil {
		t.Fatalf("detached save: %v", err)
	}
	newRequest := []byte(strings.Replace(string(request), requestID, "44444444-4444-4444-8444-444444444444", 1))
	res = doJSON(mux, http.MethodPost, path, newRequest)
	if res.Code != 409 || dispatch.calls != 1 || !strings.Contains(res.Body.String(), "playground_storyboard_has_shots") {
		t.Fatalf("existing shots must block a new request: %d %s calls=%d", res.Code, res.Body.String(), dispatch.calls)
	}
	if _, err := db.ExecContext(ctx, `UPDATE juhe_business.playground_video_storyboards SET status='ready' WHERE request_id=$1`, freshID); err != nil {
		t.Fatal(err)
	}
	res = doJSON(mux, http.MethodPost, path+"/"+freshID+"/accept", body)
	if res.Code != 409 || dispatch.calls != 1 || !strings.Contains(res.Body.String(), "playground_storyboard_has_shots") {
		t.Fatalf("existing shots must block candidate acceptance: %d %s", res.Code, res.Body.String())
	}
	var ids []string
	shotRows, err := db.QueryContext(ctx, `SELECT id FROM juhe_business.playground_video_shots WHERE system_account_id='sys_user_1' AND set_id='set'`)
	if err != nil {
		t.Fatal(err)
	}
	for shotRows.Next() {
		var id string
		if err := shotRows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := shotRows.Err(); err != nil {
		t.Fatal(err)
	}
	shotRows.Close()
	for _, id := range ids {
		if err := deps.VideoWorkbench.DeleteShot(ctx, "sys_user_1", id); err != nil {
			t.Fatal(err)
		}
	}
	res = doJSON(mux, http.MethodPost, path, newRequest)
	if res.Code != 200 || dispatch.calls != 2 || !strings.Contains(res.Body.String(), `"status":"ready"`) {
		t.Fatalf("new request after all shots deleted: %d %s calls=%d", res.Code, res.Body.String(), dispatch.calls)
	}

	settings := []byte(`{"generationSettings":{"textModelId":"chat","videoModelId":"doubao-seedance-2-0-260128","aspectRatio":"9:16","resolution":"1080p","audio":false,"durationMin":6,"durationMax":9,"targetTotalDuration":30}}`)
	res = doJSON(mux, http.MethodPatch, strings.TrimSuffix(path, "/storyboard"), settings)
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"generationSettings":`) {
		t.Fatalf("save generation settings: %d %s", res.Code, res.Body.String())
	}
	const settingsID = "55555555-5555-4555-8555-555555555555"
	settingsRequest := []byte(`{"requestId":"` + settingsID + `"}`)
	res = doJSON(mux, http.MethodPost, path, settingsRequest)
	envelope.Data = storyboardResponse{}
	if json.Unmarshal(res.Body.Bytes(), &envelope) != nil || res.Code != 200 || dispatch.calls != 3 || len(envelope.Data.Shots) != 1 {
		t.Fatalf("settings-based storyboard: %d %s calls=%d", res.Code, res.Body.String(), dispatch.calls)
	}
	params := envelope.Data.Shots[0].Input.Params
	if params.Duration != 7 || params.AspectRatio != "9:16" || params.Resolution != "1080p" || params.Audio == nil || *params.Audio {
		t.Fatalf("settings-based draft params: %+v", params)
	}
	res = doJSON(mux, http.MethodPost, path, settingsRequest)
	if res.Code != 200 || dispatch.calls != 3 {
		t.Fatalf("settings-based replay: %d %s calls=%d", res.Code, res.Body.String(), dispatch.calls)
	}
	res = doJSON(mux, http.MethodPost, path, request)
	if res.Code != 200 || dispatch.calls != 3 || !strings.Contains(res.Body.String(), `"status":"accepted"`) {
		t.Fatalf("legacy replay after settings edit: %d %s", res.Code, res.Body.String())
	}
}

func TestStoryboardLegacyReadyReplayAndAcceptPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	ctx := context.Background()
	for _, statement := range []string{
		`CREATE TABLE juhe_business.playground_video_storyboards (system_account_id text NOT NULL,set_id text NOT NULL,request_id text NOT NULL,request_hash text NOT NULL,status text NOT NULL,result_json jsonb NOT NULL DEFAULT '{}',error_message text NOT NULL DEFAULT '',created_at bigint NOT NULL,updated_at bigint NOT NULL,PRIMARY KEY(system_account_id,set_id,request_id))`,
		`INSERT INTO juhe_business.playground_video_sets(system_account_id,id,name,brief,script,api_key_id,created_at,updated_at) VALUES('sys_user_1','set','标题','简介','剧本','key_1',1,1)`,
		`INSERT INTO juhe_business.playground_video_assets(system_account_id,id,set_id,category,label,description,mime_type,data,byte_size,checksum,duration_ms,created_at) VALUES('sys_user_1','hero','set','image','角色 · 阿明','人物','image/png','x',1,'sum',0,1),('sys_user_1','unused','set','image','场景 · 雪山','场景','image/png','x',1,'sum2',0,2)`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	store := NewPGVideoWorkbenchStore(db)
	snapshot, err := store.loadStoryboardSnapshot(ctx, "sys_user_1", "set")
	if err != nil {
		t.Fatal(err)
	}
	const id = "55555555-5555-4555-8555-555555555555"
	oldReq := storyboardRequest{RequestID: id, TextModelID: "chat", VideoModelID: "old-video"}
	legacy := storyboardShot{Title: "镜头", Input: VideoWorkbenchInput{APIKeyID: "key_1", ModelID: "old-video", Params: VideoWorkbenchParams{Duration: 10, AspectRatio: "16:9", Resolution: "720p"}, PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "阿明走入"}, {Type: "text", Text: " "}, {Type: "asset", AssetID: "hero"}, {Type: "text", Text: " "}, {Type: "asset", AssetID: "unused"}}, Inputs: VideoWorkbenchMedia{ReferenceAssetIDs: []string{"hero", "unused"}}}}
	stored := storyboardStoredResult{storyboardResponse: storyboardResponse{RequestID: id, Status: "ready", VideoModelID: "old-video", Shots: []storyboardShot{legacy}}, Fingerprint: snapshot.Fingerprint}
	raw, _ := json.Marshal(stored)
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.playground_video_storyboards(system_account_id,set_id,request_id,request_hash,status,result_json,created_at,updated_at) VALUES ('sys_user_1','set',$1,$2,'ready',$3::jsonb,1,1)`, id, storyboardIntentHash(oldReq), string(raw)); err != nil {
		t.Fatal(err)
	}
	dispatch := &storyboardRecordingDispatch{}
	mux, _ := newTestRoutes(&Deps{VideoWorkbench: store, Dispatch: dispatch})
	const path = "/__aisys__/api/playground/videos/sets/set/storyboard"
	res := doJSON(mux, http.MethodPost, path, []byte(`{"requestId":"`+id+`","textModelId":"chat","videoModelId":"old-video"}`))
	var preview struct {
		Data storyboardResponse `json:"data"`
	}
	if json.Unmarshal(res.Body.Bytes(), &preview) != nil || res.Code != 200 || dispatch.calls != 0 || len(preview.Data.Shots) != 1 {
		t.Fatalf("legacy replay: %d %s", res.Code, res.Body.String())
	}
	shot := preview.Data.Shots[0]
	if shot.Input.ModelID != "old-video" || shot.Input.Params.Duration != 10 || len(shot.Input.Inputs.ReferenceAssetIDs) != 1 || shot.Input.Inputs.ReferenceAssetIDs[0] != "hero" || len(shot.MissingAssets) != 1 || len(shot.Input.PromptParts) != 3 || shot.Input.PromptParts[1].AssetID != "hero" {
		t.Fatalf("legacy projection: %+v", shot)
	}
	res = doJSON(mux, http.MethodGet, path+"/"+id, nil)
	var getPreview struct {
		Data storyboardResponse `json:"data"`
	}
	if json.Unmarshal(res.Body.Bytes(), &getPreview) != nil || res.Code != 200 || len(getPreview.Data.Shots) != 1 || getPreview.Data.Shots[0].Input.ModelID != "old-video" || len(getPreview.Data.Shots[0].Input.PromptParts) != 3 || getPreview.Data.Shots[0].Input.PromptParts[1].AssetID != "hero" {
		t.Fatalf("legacy GET projection: %d %s", res.Code, res.Body.String())
	}
	var stillRaw []byte
	if err := db.QueryRowContext(ctx, `SELECT result_json FROM juhe_business.playground_video_storyboards WHERE request_id=$1`, id).Scan(&stillRaw); err != nil {
		t.Fatal(err)
	}
	var stillStored storyboardStoredResult
	if json.Unmarshal(stillRaw, &stillStored) != nil || len(stillStored.Shots[0].Input.PromptParts) != len(legacy.Input.PromptParts) {
		t.Fatalf("legacy row changed: %s", stillRaw)
	}
	// An old client may submit the unmodified legacy candidate directly.
	body, _ := json.Marshal(storyboardAcceptRequest{Shots: []storyboardShot{legacy}})
	res = doJSON(mux, http.MethodPost, path+"/"+id+"/accept", body)
	if res.Code != 200 {
		t.Fatalf("legacy accept: %d %s", res.Code, res.Body.String())
	}
	var saved []byte
	if err := db.QueryRowContext(ctx, `SELECT draft_input FROM juhe_business.playground_video_shots`).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	var input VideoWorkbenchInput
	if json.Unmarshal(saved, &input) != nil || input.ModelID != "old-video" || input.Params.Duration != 10 || len(input.Inputs.ReferenceAssetIDs) != 1 || input.Inputs.ReferenceAssetIDs[0] != "hero" || len(input.MissingAssets) != 1 {
		t.Fatalf("legacy saved: %s", saved)
	}
	res = doJSON(mux, http.MethodGet, path+"/"+id, nil)
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"status":"accepted"`) {
		t.Fatalf("accepted recovery: %d %s", res.Code, res.Body.String())
	}
}

func TestStoryboardParseAndValidate(t *testing.T) {
	snapshot := storyboardSnapshot{APIKeyID: "key", Assets: []storyboardAsset{{ID: "img", Category: "image"}}}
	content := `{"shots":[{"title":"镜头一","scriptExcerpt":"开场","visualDescription":"角色走入画面","duration":5,"aspectRatio":"16:9","resolution":"720p","referenceAssetIds":["img"],"missingAssets":["背景音乐"]}]}`
	body, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
	shots, err := parseStoryboardCompletion(body, snapshot, "video", VideoWorkbenchParams{Duration: 10, AspectRatio: "16:9", Resolution: "720p"})
	if err != nil || len(shots) != 1 || len(shots[0].Input.Inputs.ReferenceAssetIDs) != 0 || len(shots[0].MissingAssets) != 2 {
		t.Fatalf("unexpected parsed result: %+v, %v", shots, err)
	}
	assets := map[string]storyboardAsset{"img": snapshot.Assets[0]}
	if err := validateAcceptedStoryboardShot(shots[0], "key", assets); err != nil {
		t.Fatalf("a missing asset note should not prevent a valid draft: %v", err)
	}
	shots[0].Input.Inputs.ReferenceAssetIDs = []string{"unknown"}
	if err := validateAcceptedStoryboardShot(shots[0], "key", assets); err == nil {
		t.Fatal("unknown asset must not be accepted")
	}
}

func TestStoryboardRejectsInvalidModelOutput(t *testing.T) {
	for _, content := range []string{`{}`, `{"shots":[]}`, `{"shots":[{"title":"","visualDescription":"x"}]}`, `not json`} {
		body, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
		if _, err := parseStoryboardCompletion(body, storyboardSnapshot{}, "video", workbenchDefaultParams); err == nil {
			t.Fatalf("accepted %q", content)
		}
	}
}

func TestStoryboardFingerprintAndIntent(t *testing.T) {
	snapshot := storyboardSnapshot{SetID: "set", Script: "script", Assets: []storyboardAsset{{ID: "a", Description: "one"}}, Shots: []storyboardSnapshotShot{{ID: "s", SortIndex: 1}}}
	initial := fingerprintStoryboardSnapshot(snapshot)
	snapshot.Assets[0].Description = "two"
	if fingerprintStoryboardSnapshot(snapshot) == initial {
		t.Fatal("description edit must invalidate snapshot")
	}
	req := storyboardRequest{TextModelID: "chat", VideoModelID: "video"}
	oldRaw, _ := json.Marshal([]string{"chat", "video"})
	oldHash := sha256.Sum256(oldRaw)
	if storyboardIntentHash(req) != hex.EncodeToString(oldHash[:]) {
		t.Fatal("legacy hash changed")
	}
	if storyboardIntentHash(req) == storyboardIntentHash(storyboardRequest{TextModelID: "other", VideoModelID: "video"}) {
		t.Fatal("different model requests must conflict")
	}
	params := VideoWorkbenchParams{Duration: 10, AspectRatio: "16:9", Resolution: "720p"}
	req.VideoParams = &params
	first := storyboardIntentHash(req)
	params.Duration = 11
	if storyboardIntentHash(req) == first {
		t.Fatal("different parameters must conflict")
	}
}

func TestStoryboardStrictRequestAndCompletion(t *testing.T) {
	var req storyboardRequest
	if err := decodeStoryboardJSON([]byte(`{"requestId":"x"}`), &req); err != nil {
		t.Fatal(err)
	}
	if err := decodeStoryboardJSON([]byte(`{"requestId":"x"} {}`), &req); err == nil {
		t.Fatal("trailing JSON accepted")
	}
	if _, err := parseStoryboardCompletion([]byte(`{"choices":[]}`), storyboardSnapshot{}, "video", workbenchDefaultParams); err == nil || !strings.Contains(err.Error(), "choices") {
		t.Fatalf("missing choices returned %v", err)
	}
}

func TestStoryboardStoredResultRoundTrip(t *testing.T) {
	want := storyboardStoredResult{storyboardResponse: storyboardResponse{RequestID: "request", Status: "ready", VideoModelID: "video", VideoParams: &VideoWorkbenchParams{Duration: 10}, Shots: []storyboardShot{{Title: "title"}}}, Fingerprint: "fingerprint"}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got storyboardStoredResult
	if err := json.Unmarshal(raw, &got); err != nil || got.Fingerprint != want.Fingerprint || got.VideoModelID != want.VideoModelID || got.VideoParams == nil || got.VideoParams.Duration != 10 || got.RequestID != want.RequestID || len(got.Shots) != 1 {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
}

func TestStoryboardAssetAnchoringAndRoles(t *testing.T) {
	assets := map[string]storyboardAsset{
		"hero":  {ID: "hero", Category: "image", Label: "角色 · 阿明"},
		"scene": {ID: "scene", Category: "image", Label: "场景 · 雪山"},
		"audio": {ID: "audio", Category: "audio", Label: "配音"},
	}
	parts, found := parseStoryboardAssetMarkers("阿明[[asset:hero]]走进雪山[[asset:scene]]，阿明[[asset:hero]]回头")
	ids := storyboardPromptAssetIDs(parts)
	if !found || len(parts) != 7 || len(ids) != 2 || ids[0] != "hero" || ids[1] != "scene" || parts[1].AssetID != "hero" || parts[3].AssetID != "scene" || parts[5].AssetID != "hero" {
		t.Fatalf("marker positions: %+v ids=%v", parts, ids)
	}
	legacyParts, missing := anchorLegacyStoryboardImages("阿明走进雪山", []string{"scene", "hero"}, assets)
	legacyIDs := storyboardPromptAssetIDs(legacyParts)
	if len(missing) != 0 || len(legacyIDs) != 2 || legacyIDs[0] != "hero" || legacyIDs[1] != "scene" {
		t.Fatalf("legacy positions: %+v missing=%v", legacyParts, missing)
	}
	assets["other"] = storyboardAsset{ID: "other", Category: "image", Label: "道具 · 阿明"}
	legacyParts, missing = anchorLegacyStoryboardImages("阿明走进空屋", []string{"hero", "scene"}, assets)
	if len(storyboardPromptAssetIDs(legacyParts)) != 0 || len(missing) != 2 {
		t.Fatalf("ambiguous or absent references must remain unresolved: %+v missing=%v", legacyParts, missing)
	}
	edited := storyboardShot{Input: VideoWorkbenchInput{PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "阿明"}, {Type: "asset", AssetID: "hero"}, {Type: "text", Text: " "}, {Type: "asset", AssetID: "scene"}}, Inputs: VideoWorkbenchMedia{ReferenceAssetIDs: []string{"hero", "scene"}}}}
	normalizeLegacyStoryboardShot(&edited, assets)
	if len(edited.Input.PromptParts) != 4 || len(edited.Input.Inputs.ReferenceAssetIDs) != 2 {
		t.Fatalf("edited legacy anchors lost: %+v", edited.Input)
	}
	shot := storyboardShot{Title: "镜头", Input: VideoWorkbenchInput{APIKeyID: "key", ModelID: "video", Params: VideoWorkbenchParams{Duration: 10, AspectRatio: "16:9", Resolution: "720p"}, PromptParts: parts, Inputs: VideoWorkbenchMedia{ReferenceAssetIDs: ids, ReferenceAudioAssetIDs: []string{"scene"}}}}
	if validateAcceptedStoryboardShot(shot, "key", assets) == nil {
		t.Fatal("duplicate reference roles must be rejected")
	}
	shot.Input.Inputs.ReferenceAudioAssetIDs = []string{"hero"}
	if validateAcceptedStoryboardShot(shot, "key", assets) == nil {
		t.Fatal("wrong asset category must be rejected")
	}
	shot.Input.Inputs.ReferenceAudioAssetIDs = []string{"unknown"}
	if validateAcceptedStoryboardShot(shot, "key", assets) == nil {
		t.Fatal("unknown asset must be rejected")
	}
}

func TestStoryboardAssignedAudioMarkerRecovery(t *testing.T) {
	assets := map[string]storyboardAsset{
		"image":      {ID: "image", Category: "image"},
		"audio":      {ID: "audio", Category: "audio", DurationMS: 5000},
		"unassigned": {ID: "unassigned", Category: "audio", DurationMS: 5000},
	}
	model := "doubao-seedance-2-0-260128"
	shot := storyboardShot{Title: "镜头", Input: VideoWorkbenchInput{
		APIKeyID: "key", ModelID: model, Params: VideoWorkbenchParams{Duration: 6, AspectRatio: "16:9", Resolution: "720p"},
		PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "人物"}, {Type: "asset", AssetID: "image"}, {Type: "text", Text: "听见雨声"}, {Type: "asset", AssetID: "audio"}, {Type: "text", Text: "走来"}},
		Inputs:      VideoWorkbenchMedia{ReferenceAssetIDs: []string{"image"}, ReferenceAudioAssetIDs: []string{"audio"}},
	}, MissingAssets: []string{"素材 audio 不是图片", "素材引用或视频参数无效，请修改后确认", "素材组合不符合所选视频型号，请调整后确认", "保留其他提醒"}}
	normalizeStoryboardAssignedAudio(&shot, "key", assets)
	if len(shot.Input.PromptParts) != 4 || len(shot.Input.Inputs.ReferenceAssetIDs) != 1 || shot.Input.Inputs.ReferenceAssetIDs[0] != "image" || len(shot.Input.Inputs.ReferenceAudioAssetIDs) != 1 || shot.Input.Inputs.ReferenceAudioAssetIDs[0] != "audio" || len(shot.MissingAssets) != 1 || shot.MissingAssets[0] != "保留其他提醒" {
		t.Fatalf("recovered candidate = %+v", shot)
	}
	parts := []VideoWorkbenchPromptPart{{Type: "asset", AssetID: "unassigned"}, {Type: "asset", AssetID: "unknown"}}
	if got, removed := removeAssignedAudioMarkers(parts, nil, assets); len(got) != 2 || len(removed) != 0 {
		t.Fatalf("unassigned or unknown asset was removed: %+v %v", got, removed)
	}
	shot.Input.PromptParts = append(shot.Input.PromptParts, VideoWorkbenchPromptPart{Type: "asset", AssetID: "audio"}, VideoWorkbenchPromptPart{Type: "asset", AssetID: "unknown"})
	shot.Input.Inputs.ReferenceAssetIDs = []string{"image", "audio", "unknown"}
	shot.MissingAssets = []string{"素材 audio 不是图片", "素材引用或视频参数无效，请修改后确认"}
	normalizeStoryboardAssignedAudio(&shot, "key", assets)
	if len(shot.MissingAssets) != 1 || shot.MissingAssets[0] != "素材引用或视频参数无效，请修改后确认" {
		t.Fatalf("unrelated invalid reference was hidden: %+v", shot.MissingAssets)
	}
}

func TestStoryboardReferenceAudioConstraints(t *testing.T) {
	model20, ok20 := workbenchModelCapability("doubao-seedance-2-0-260128")
	model25, ok25 := workbenchModelCapability("doubao-seedance-2-5-260628")
	if !ok20 || !ok25 {
		t.Fatal("expected supported video models")
	}
	assets := map[string]storyboardAsset{
		"image": {ID: "image", Category: "image"},
		"short": {ID: "short", Category: "audio", DurationMS: 1675},
		"long":  {ID: "long", Category: "audio", DurationMS: 30000},
		"valid": {ID: "valid", Category: "audio", DurationMS: 2000},
		"rest":  {ID: "rest", Category: "audio", DurationMS: 13000},
	}
	media := VideoWorkbenchMedia{ReferenceAssetIDs: []string{"image"}, ReferenceAudioAssetIDs: []string{"short"}}
	if len(storyboardMediaIssues(media, model20, assets)) == 0 {
		t.Fatal("short reference audio accepted")
	}
	media.ReferenceAudioAssetIDs = []string{"long"}
	if len(storyboardMediaIssues(media, model20, assets)) == 0 {
		t.Fatal("30-second reference accepted for 2.0")
	}
	if len(storyboardMediaIssues(media, model25, assets)) != 0 {
		t.Fatal("30-second reference rejected for 2.5")
	}
	media.ReferenceAudioAssetIDs = []string{"valid", "rest"}
	if len(storyboardMediaIssues(media, model20, assets)) != 0 {
		t.Fatal("15-second reference rejected for 2.0")
	}
	media.ReferenceAudioAssetIDs = nil

	snapshot := storyboardSnapshot{APIKeyID: "key", Assets: []storyboardAsset{assets["image"], assets["short"]}}
	content := `{"shots":[{"title":"镜头","visualDescription":"人物[[asset:image]]","referenceAudioAssetIds":["short"]}]}`
	body, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
	shots, err := parseStoryboardCompletion(body, snapshot, model20.ModelID, VideoWorkbenchParams{Duration: 10, AspectRatio: "16:9", Resolution: "720p"})
	if err != nil || len(shots) != 1 || len(shots[0].Input.Inputs.ReferenceAudioAssetIDs) != 1 || len(shots[0].MissingAssets) == 0 {
		t.Fatalf("invalid candidate must remain editable with issue: %+v %v", shots, err)
	}
}
