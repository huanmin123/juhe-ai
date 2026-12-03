package playground

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// 此夹具只在 pgtestkit 授权的隔离数据库内建表，不连接工作台开发数据。
func newVideoWorkbenchFlowPG(t *testing.T) *sql.DB {
	t.Helper()
	return pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		statements := []string{
			`CREATE SCHEMA IF NOT EXISTS juhe_business`,
			`CREATE TABLE juhe_business.playground_video_sets (system_account_id text NOT NULL,id text NOT NULL,name text NOT NULL,brief text NOT NULL DEFAULT '',script text NOT NULL DEFAULT '',api_key_id text NOT NULL DEFAULT '',generation_settings jsonb,created_at bigint NOT NULL,updated_at bigint NOT NULL,PRIMARY KEY(system_account_id,id))`,
			`CREATE TABLE juhe_business.playground_video_assets (system_account_id text NOT NULL,id text NOT NULL,set_id text NOT NULL,category text NOT NULL,label text NOT NULL,description text NOT NULL DEFAULT '',archived boolean NOT NULL DEFAULT false,mime_type text NOT NULL,data bytea NOT NULL,byte_size bigint NOT NULL,checksum text NOT NULL,duration_ms bigint NOT NULL DEFAULT 0,created_at bigint NOT NULL,external_url text NOT NULL DEFAULT '',PRIMARY KEY(system_account_id,id),FOREIGN KEY(system_account_id,set_id) REFERENCES juhe_business.playground_video_sets(system_account_id,id) ON DELETE CASCADE)`,
			`CREATE TABLE juhe_business.playground_video_shots (system_account_id text NOT NULL,id text NOT NULL,set_id text NOT NULL,sort_index integer NOT NULL,title text NOT NULL DEFAULT '',script_excerpt text NOT NULL DEFAULT '',draft_input jsonb NOT NULL,latest_generation_id text NOT NULL DEFAULT '',preferred_generation_id text NOT NULL DEFAULT '',created_at bigint NOT NULL,updated_at bigint NOT NULL,PRIMARY KEY(system_account_id,id),FOREIGN KEY(system_account_id,set_id) REFERENCES juhe_business.playground_video_sets(system_account_id,id) ON DELETE CASCADE)`,
			`CREATE TABLE juhe_business.playground_video_generations (system_account_id text NOT NULL,id text NOT NULL,set_id text NOT NULL,shot_id text NOT NULL,attempt_no integer NOT NULL,request_id text NOT NULL,request_hash text NOT NULL,request_snapshot_json jsonb NOT NULL,status text NOT NULL,media_job_id text NOT NULL DEFAULT '',error_message text NOT NULL DEFAULT '',last_known_status text NOT NULL DEFAULT '',tracking_state text NOT NULL DEFAULT 'available',tracking_error text NOT NULL DEFAULT '',input_tail_mime text NOT NULL DEFAULT '',input_tail_data bytea NOT NULL DEFAULT ''::bytea,created_at bigint NOT NULL,updated_at bigint NOT NULL,completed_at bigint NOT NULL DEFAULT 0,PRIMARY KEY(system_account_id,id),UNIQUE(system_account_id,shot_id,attempt_no),FOREIGN KEY(system_account_id,shot_id) REFERENCES juhe_business.playground_video_shots(system_account_id,id) ON DELETE CASCADE,FOREIGN KEY(system_account_id,set_id) REFERENCES juhe_business.playground_video_sets(system_account_id,id) ON DELETE CASCADE)`,
			`CREATE TABLE juhe_business.playground_video_request_dedup (system_account_id text NOT NULL,request_id text NOT NULL,request_hash text NOT NULL,target_set_id text NOT NULL,target_shot_id text NOT NULL,generation_id text NOT NULL,deleted boolean NOT NULL DEFAULT false,created_at bigint NOT NULL,PRIMARY KEY(system_account_id,request_id))`,
			`CREATE TABLE juhe_business.playground_video_tail_frames (system_account_id text NOT NULL,generation_id text NOT NULL,mime_type text NOT NULL,data bytea NOT NULL,expires_at bigint NOT NULL,PRIMARY KEY(system_account_id,generation_id),FOREIGN KEY(system_account_id,generation_id) REFERENCES juhe_business.playground_video_generations(system_account_id,id) ON DELETE CASCADE)`,
			`CREATE TABLE juhe_business.playground_video_artifacts (system_account_id text NOT NULL,generation_id text NOT NULL,set_id text NOT NULL,shot_id text NOT NULL,mime_type text NOT NULL,byte_size bigint NOT NULL,checksum text NOT NULL,chunk_count integer NOT NULL,created_at bigint NOT NULL,input_tail_mime text NOT NULL DEFAULT '',input_tail_data bytea NOT NULL DEFAULT ''::bytea,PRIMARY KEY(system_account_id,generation_id),FOREIGN KEY(system_account_id,generation_id) REFERENCES juhe_business.playground_video_generations(system_account_id,id) ON DELETE CASCADE)`,
			`CREATE TABLE juhe_business.playground_video_artifact_chunks (system_account_id text NOT NULL,generation_id text NOT NULL,chunk_index integer NOT NULL,data bytea NOT NULL,PRIMARY KEY(system_account_id,generation_id,chunk_index),FOREIGN KEY(system_account_id,generation_id) REFERENCES juhe_business.playground_video_artifacts(system_account_id,generation_id) ON DELETE CASCADE)`,
		}
		for _, statement := range statements {
			if _, err := db.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	})
}

func TestVideoWorkbenchDispatchReceiptClassification(t *testing.T) {
	tests := []struct {
		name        string
		response    scriptedResponse
		status, job string
	}{
		{"accepted", scriptedResponse{Body: []byte(`{"task_id":"video_job_1"}`)}, "queued", "video_job_1"},
		{"rejected", scriptedResponse{Status: 400, Body: []byte(`{"error":{"message":"invalid"}}`)}, "failed", ""},
		{"server error", scriptedResponse{Status: 503, Body: []byte(`unavailable`)}, "submission_unknown", ""},
		{"invalid receipt", scriptedResponse{Body: []byte(`{"task_id":"bad/id"}`)}, "submission_unknown", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dispatch := &mockDispatch{script: []scriptedResponse{tt.response}}
			rt := &playgroundRoutes{deps: &Deps{Dispatch: dispatch}}
			status, job, _ := rt.dispatchWorkbenchCreate(context.Background(), Scope{ViewerID: "sys_user_1"}, "key_1", []byte(`{}`))
			if status != tt.status || job != tt.job {
				t.Fatalf("receipt = %q, %q; want %q, %q", status, job, tt.status, tt.job)
			}
			if len(dispatch.calls) != 1 || dispatch.calls[0].Request.Method != http.MethodPost || dispatch.calls[0].Request.Path != workbenchVideoPath {
				t.Fatalf("unexpected dispatch: %+v", dispatch.calls)
			}
		})
	}
}

func TestVideoWorkbenchHTTPPromptLifecycleAndIdempotencyPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	dispatch := &mockDispatch{script: []scriptedResponse{
		{Body: []byte(`{"task_id":"video_job_1"}`)},
		{Body: []byte(`{"status":"in_progress"}`)},
		{Body: []byte(`{"status":"completed"}`)},
		{Status: http.StatusNotFound},
		{Header: http.Header{"Content-Type": []string{"video/mp4"}}, Body: mockupstream.PlayableMP4Payload()},
		{Body: []byte(`{"task_id":"video_job_2"}`)},
	}}
	deps := &Deps{VideoWorkbench: NewPGVideoWorkbenchStore(db), Dispatch: dispatch, KeyModels: &mockKeyModels{rows: map[string][]KeyModelRow{
		"key_1": {{ModelID: "doubao-seedance-2-0-260128", Kind: KindVideo, ProviderCode: "volcengine"}},
	}}}
	mux, _ := newTestRoutes(deps)
	const prefix = "/__aisys__/api/playground/videos"
	body := []byte(`{"requestId":"11111111-1111-4111-8111-111111111111","apiKeyId":"key_1","modelId":"doubao-seedance-2-0-260128","promptParts":[{"type":"text","text":"海边日出"}]}`)
	if response := doJSON(mux, http.MethodPost, prefix+"/start", body); response.Code != http.StatusConflict {
		t.Fatalf("start without set: %d %s", response.Code, response.Body.String())
	}
	set, err := deps.VideoWorkbench.CreateSet(context.Background(), "sys_user_1", "集", "描述", "剧本", "key_1")
	if err != nil {
		t.Fatal(err)
	}
	body = bytes.Replace(body, []byte(`{"requestId"`), []byte(`{"setId":"`+set.ID+`","requestId"`), 1)
	parseReceipt := func(responseBody []byte) videoWorkbenchGenerationDTO {
		t.Helper()
		var envelope struct {
			Data videoWorkbenchGenerationDTO `json:"data"`
		}
		if err := json.Unmarshal(responseBody, &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data
	}
	created := doJSON(mux, http.MethodPost, prefix+"/start", body)
	if created.Code != http.StatusOK {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	receipt := parseReceipt(created.Body.Bytes())
	if receipt.Status != "queued" || receipt.SetID == "" || receipt.ShotID == "" || receipt.GenerationID == "" || receipt.AttemptNo != 1 {
		t.Fatalf("receipt: %+v", receipt)
	}
	if len(dispatch.calls) != 1 {
		t.Fatalf("create dispatches = %d", len(dispatch.calls))
	}
	var outbound map[string]any
	if err := json.Unmarshal(dispatch.calls[0].Request.Body, &outbound); err != nil {
		t.Fatal(err)
	}
	// 出站 prompt 是编译对象（workbenchCompiledPrompt：Text + 各引用 ID/URL
	// 列表），纯文本请求只落 Text，引用列表为 null。
	promptObject, _ := outbound["prompt"].(map[string]any)
	if promptObject == nil || promptObject["Text"] != "海边日出" || promptObject["ImageIDs"] != nil || promptObject["AudioIDs"] != nil || promptObject["VideoIDs"] != nil || promptObject["VideoURLs"] != nil || outbound["model"] != "doubao-seedance-2-0-260128" || dispatch.calls[0].Request.APIKeyID != "key_1" || dispatch.calls[0].Request.OwnerID != "sys_user_1" {
		t.Fatalf("outbound: %+v", dispatch.calls[0].Request)
	}
	if _, ok := outbound["input_images"]; ok || outbound["return_last_frame"] != true {
		t.Fatalf("text-only request must request a tail without sending images: %+v", outbound)
	}

	replayed := doJSON(mux, http.MethodPost, prefix+"/start", body)
	if replayed.Code != http.StatusOK || parseReceipt(replayed.Body.Bytes()).GenerationID != receipt.GenerationID || len(dispatch.calls) != 1 {
		t.Fatalf("replay: %d %s, calls=%d", replayed.Code, replayed.Body.String(), len(dispatch.calls))
	}
	conflicting := doJSON(mux, http.MethodPost, prefix+"/start", bytes.Replace(body, []byte("海边日出"), []byte("山间日出"), 1))
	if conflicting.Code != http.StatusConflict || len(dispatch.calls) != 1 {
		t.Fatalf("conflicting replay: %d %s, calls=%d", conflicting.Code, conflicting.Body.String(), len(dispatch.calls))
	}

	path := prefix + "/generations/" + receipt.GenerationID
	running := doJSON(mux, http.MethodGet, path, nil)
	if running.Code != http.StatusOK || parseReceipt(running.Body.Bytes()).Status != "running" {
		t.Fatalf("running: %d %s", running.Code, running.Body.String())
	}
	completed := doJSON(mux, http.MethodGet, path, nil)
	if completed.Code != http.StatusOK || parseReceipt(completed.Body.Bytes()).Status != "completed" || !parseReceipt(completed.Body.Bytes()).TailFramePending {
		t.Fatalf("completed: %d %s", completed.Code, completed.Body.String())
	}
	lateReplay := doJSON(mux, http.MethodPost, prefix+"/start", body)
	if lateReplay.Code != http.StatusOK || parseReceipt(lateReplay.Body.Bytes()).Status != "completed" || len(dispatch.calls) != 5 {
		t.Fatalf("late replay: %d %s, calls=%d", lateReplay.Code, lateReplay.Body.String(), len(dispatch.calls))
	}
	content := doJSON(mux, http.MethodGet, path+"/content?download=1", nil)
	if content.Code != http.StatusOK || !bytes.Equal(content.Body.Bytes(), mockupstream.PlayableMP4Payload()) || content.Header().Get("Content-Type") != "video/mp4" || !strings.Contains(content.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("content: %d %v %q", content.Code, content.Header(), content.Body.String())
	}
	if len(dispatch.calls) != 5 || dispatch.calls[1].Request.Path != workbenchVideoPath+"/video_job_1" || dispatch.calls[4].Request.Path != workbenchVideoPath+"/video_job_1/content" {
		t.Fatalf("dispatch sequence: %+v", dispatch.calls)
	}
	redoBody, err := json.Marshal(videoWorkbenchCreateRequest{
		RequestID: "22222222-2222-4222-8222-222222222222",
		VideoWorkbenchInput: VideoWorkbenchInput{
			APIKeyID: "key_1", ModelID: "doubao-seedance-2-0-260128",
			PromptParts:            []VideoWorkbenchPromptPart{{Type: "text", Text: "海边日出"}},
			ReplayFromGenerationID: receipt.GenerationID,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	redo := doJSON(mux, http.MethodPost, prefix+"/shots/"+receipt.ShotID+"/generate", redoBody)
	if redo.Code != http.StatusOK {
		t.Fatalf("redo: %d %s", redo.Code, redo.Body.String())
	}
	second := parseReceipt(redo.Body.Bytes())
	if second.Status != "queued" || second.SetID != receipt.SetID || second.ShotID != receipt.ShotID || second.GenerationID == receipt.GenerationID || second.AttemptNo != 2 || len(dispatch.calls) != 6 {
		t.Fatalf("redo receipt: %+v; dispatches=%d", second, len(dispatch.calls))
	}
	var sets, shots, generations int
	for _, item := range []struct {
		table string
		count *int
	}{{videoWorkbenchSetsTable, &sets}, {videoWorkbenchShotsTable, &shots}, {videoWorkbenchGenerationsTable, &generations}} {
		if err := db.QueryRow("SELECT count(*) FROM " + item.table).Scan(item.count); err != nil {
			t.Fatal(err)
		}
	}
	if sets != 1 || shots != 1 || generations != 2 {
		t.Fatalf("persisted sets/shots/generations = %d/%d/%d", sets, shots, generations)
	}
}

func TestVideoWorkbenchHTTPImageReferencePG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	dispatch := &mockDispatch{script: []scriptedResponse{{Body: []byte(`{"task_id":"video_ref_1"}`)}}}
	deps := &Deps{VideoWorkbench: NewPGVideoWorkbenchStore(db), VideoAssets: NewPGVideoWorkbenchAssetStore(db), Dispatch: dispatch, KeyModels: &mockKeyModels{rows: map[string][]KeyModelRow{
		"key_1": {{ModelID: "doubao-seedance-2-0-260128", Kind: KindVideo, ProviderCode: "volcengine"}},
	}}}
	mux, _ := newTestRoutes(deps)
	const prefix = "/__aisys__/api/playground/videos"
	set := doJSON(mux, http.MethodPost, prefix+"/sets", []byte(`{"name":"参考图测试","brief":"描述","script":"剧本","apiKeyId":"key_1"}`))
	if set.Code != http.StatusOK {
		t.Fatalf("create set: %d %s", set.Code, set.Body.String())
	}
	var setEnvelope struct {
		Data struct {
			SetID string `json:"setId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(set.Body.Bytes(), &setEnvelope); err != nil || setEnvelope.Data.SetID == "" {
		t.Fatalf("set response: %s, %v", set.Body.String(), err)
	}
	setID := setEnvelope.Data.SetID
	var uploadBody bytes.Buffer
	writer := multipart.NewWriter(&uploadBody)
	_ = writer.WriteField("label", "reference.png")
	_ = writer.WriteField("description", "参考图片")
	file, err := writer.CreateFormFile("file", "reference.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(pngOnePixel); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	uploadRequest := httptest.NewRequest(http.MethodPost, prefix+"/sets/"+setID+"/assets", &uploadBody)
	uploadRequest.Header.Set("Content-Type", writer.FormDataContentType())
	upload := httptest.NewRecorder()
	mux.ServeHTTP(upload, uploadRequest)
	if upload.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", upload.Code, upload.Body.String())
	}
	var assetEnvelope struct {
		Data VideoWorkbenchAsset `json:"data"`
	}
	if err := json.Unmarshal(upload.Body.Bytes(), &assetEnvelope); err != nil || assetEnvelope.Data.ID == "" {
		t.Fatalf("asset: %s, %v", upload.Body.String(), err)
	}
	assetID := assetEnvelope.Data.ID
	content := doJSON(mux, http.MethodGet, prefix+"/sets/"+setID+"/assets/"+assetID+"/content", nil)
	if content.Code != http.StatusOK || !bytes.Equal(content.Body.Bytes(), pngOnePixel) {
		t.Fatalf("asset content: %d", content.Code)
	}
	body, err := json.Marshal(videoWorkbenchCreateRequest{SetID: setID, RequestID: "33333333-3333-4333-8333-333333333333", VideoWorkbenchInput: VideoWorkbenchInput{
		APIKeyID: "key_1", ModelID: "doubao-seedance-2-0-260128",
		PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "让 "}, {Type: "asset", AssetID: assetID}, {Type: "text", Text: " 转身"}},
		Params:      VideoWorkbenchParams{Duration: 10, AspectRatio: "16:9", Resolution: "720p"},
		Inputs:      VideoWorkbenchMedia{ReferenceAssetIDs: []string{assetID}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	created := doJSON(mux, http.MethodPost, prefix+"/start", body)
	if created.Code != http.StatusOK {
		t.Fatalf("reference create: %d %s", created.Code, created.Body.String())
	}
	var generationEnvelope struct {
		Data videoWorkbenchGenerationDTO `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &generationEnvelope); err != nil || generationEnvelope.Data.GenerationID == "" {
		t.Fatalf("reference receipt: %s, %v", created.Body.String(), err)
	}
	// 出站 prompt 是编译对象（workbenchCompiledPrompt）：Text 落 @ImageN 编
	// 译文，ImageIDs 绑定素材稳定 ID，未引用的音频/视频列表为空。
	var outbound struct {
		Prompt struct {
			Text      string   `json:"Text"`
			ImageIDs  []string `json:"ImageIDs"`
			AudioIDs  []string `json:"AudioIDs"`
			VideoIDs  []string `json:"VideoIDs"`
			VideoURLs []string `json:"VideoURLs"`
		} `json:"prompt"`
		Images  []struct{ Role, URL string } `json:"input_images"`
		Seconds int                          `json:"seconds"`
	}
	if err := json.Unmarshal(dispatch.calls[0].Request.Body, &outbound); err != nil {
		t.Fatal(err)
	}
	if outbound.Prompt.Text != "让 @Image1 转身" || len(outbound.Prompt.ImageIDs) != 1 || outbound.Prompt.ImageIDs[0] != assetID || len(outbound.Prompt.AudioIDs) != 0 || len(outbound.Prompt.VideoIDs) != 0 || len(outbound.Prompt.VideoURLs) != 0 || outbound.Seconds != 10 || len(outbound.Images) != 1 || outbound.Images[0].Role != "reference_image" || !strings.HasPrefix(outbound.Images[0].URL, "data:image/png;base64,") {
		t.Fatalf("reference dispatch: %+v", outbound)
	}
	blocked := doJSON(mux, http.MethodDelete, prefix+"/sets/"+setID+"/assets/"+assetID, nil)
	if blocked.Code != http.StatusConflict {
		t.Fatalf("active asset deletion: %d %s", blocked.Code, blocked.Body.String())
	}
	// abandon 只收敛本地跟踪（设计 §素材生命周期：任何版本引用存在即 409），
	// abandoned 的 V1 快照仍占用素材，不得静默解除版本引用。
	abandoned := doJSON(mux, http.MethodPost, prefix+"/generations/"+generationEnvelope.Data.GenerationID+"/abandon", nil)
	if abandoned.Code != http.StatusOK {
		t.Fatalf("abandon: %d %s", abandoned.Code, abandoned.Body.String())
	}
	stillBlocked := doJSON(mux, http.MethodDelete, prefix+"/sets/"+setID+"/assets/"+assetID, nil)
	if stillBlocked.Code != http.StatusConflict || !strings.Contains(stillBlocked.Body.String(), "V1") {
		t.Fatalf("abandoned generation must keep the version reference: %d %s", stillBlocked.Code, stillBlocked.Body.String())
	}
	history := doJSON(mux, http.MethodGet, prefix+"/generations/"+generationEnvelope.Data.GenerationID+"/input-snapshot", nil)
	var snapshotEnvelope struct {
		Data videoWorkbenchGenerationDTO `json:"data"`
	}
	if history.Code != http.StatusOK || json.Unmarshal(history.Body.Bytes(), &snapshotEnvelope) != nil {
		t.Fatalf("history snapshot: %d %s", history.Code, history.Body.String())
	}
	snapshots := snapshotEnvelope.Data.Inputs.AssetSnapshots
	if len(snapshots) != 1 || snapshots[0].ID != assetID || snapshots[0].Label != "reference.png" || snapshots[0].Checksum != assetEnvelope.Data.Checksum || snapshots[0].Role != "reference_image" {
		t.Fatalf("deleted asset snapshot missing: %+v", snapshots)
	}
}

func TestVideoWorkbenchProjectAndAssetContractPG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	dispatch := &mockDispatch{script: []scriptedResponse{{Body: []byte(`{"task_id":"project_job"}`)}}}
	deps := &Deps{VideoWorkbench: NewPGVideoWorkbenchStore(db), VideoAssets: NewPGVideoWorkbenchAssetStore(db), Dispatch: dispatch, KeyModels: &mockKeyModels{rows: map[string][]KeyModelRow{
		"key_1": {{ModelID: "doubao-seedance-2-0-260128", Kind: KindVideo, ProviderCode: "volcengine"}},
		"key_2": {{ModelID: "doubao-seedance-2-0-260128", Kind: KindVideo, ProviderCode: "volcengine"}},
	}}}
	mux, _ := newTestRoutes(deps)
	const prefix = "/__aisys__/api/playground/videos"
	for _, body := range []string{`{"name":"集","brief":"描述","script":"剧本"}`, `{"name":"集","brief":" ","script":"剧本","apiKeyId":"key_1"}`} {
		if got := doJSON(mux, http.MethodPost, prefix+"/sets", []byte(body)); got.Code != http.StatusBadRequest {
			t.Fatalf("invalid create: %d %s", got.Code, got.Body.String())
		}
	}
	_, err := db.Exec(`INSERT INTO juhe_business.playground_video_sets (system_account_id,id,name,created_at,updated_at) VALUES ('sys_user_1','legacy','旧集',1,1)`)
	if err != nil {
		t.Fatal(err)
	}
	legacy := doJSON(mux, http.MethodGet, prefix+"/sets/legacy", nil)
	if legacy.Code != http.StatusOK || !strings.Contains(legacy.Body.String(), `"apiKeyId":""`) {
		t.Fatalf("legacy detail: %d %s", legacy.Code, legacy.Body.String())
	}
	if got := doJSON(mux, http.MethodPost, prefix+"/sets/legacy/shots", []byte(`{"promptParts":[{"type":"text","text":"画面"}]}`)); got.Code != http.StatusConflict {
		t.Fatalf("legacy draft: %d %s", got.Code, got.Body.String())
	}
	if got := doJSON(mux, http.MethodPatch, prefix+"/sets/legacy", []byte(`{"brief":" ","apiKeyId":"key_1"}`)); got.Code != http.StatusBadRequest {
		t.Fatalf("invalid patch: %d %s", got.Code, got.Body.String())
	}
	if got := doJSON(mux, http.MethodPatch, prefix+"/sets/legacy", []byte(`{"brief":"描述","script":"剧本","apiKeyId":"key_1"}`)); got.Code != http.StatusOK {
		t.Fatalf("fill legacy: %d %s", got.Code, got.Body.String())
	}
	asset, err := deps.VideoAssets.UploadVideoWorkbenchAsset(context.Background(), "sys_user_1", "legacy", "角色", "旧描述", "a.png", "image/png", pngOnePixel)
	if err != nil {
		t.Fatal(err)
	}
	asset, err = deps.VideoAssets.UpdateVideoWorkbenchAsset(context.Background(), "sys_user_1", "legacy", asset.ID, "角色新名", "新描述")
	if err != nil || asset.Description != "新描述" {
		t.Fatalf("asset update: %+v %v", asset, err)
	}
	input := VideoWorkbenchInput{ModelID: "doubao-seedance-2-0-260128", PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "画面"}}, Inputs: VideoWorkbenchMedia{ReferenceAssetIDs: []string{asset.ID}}}
	body, _ := json.Marshal(videoWorkbenchCreateRequest{SetID: "legacy", RequestID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", VideoWorkbenchInput: input})
	first := videoFlowReceipt(t, doJSON(mux, http.MethodPost, prefix+"/start", body))
	if first.Inputs.APIKeyID != "key_1" || len(first.Inputs.AssetSnapshots) != 1 || first.Inputs.AssetSnapshots[0].Description != "新描述" {
		t.Fatalf("snapshot: %+v", first.Inputs)
	}
	if got := doJSON(mux, http.MethodPatch, prefix+"/sets/legacy", []byte(`{"apiKeyId":"key_2"}`)); got.Code != http.StatusOK {
		t.Fatalf("change key: %d %s", got.Code, got.Body.String())
	}
	replay := videoFlowReceipt(t, doJSON(mux, http.MethodPost, prefix+"/start", body))
	if replay.GenerationID != first.GenerationID || replay.Inputs.APIKeyID != "key_1" || len(dispatch.calls) != 1 {
		t.Fatalf("replay after key change: %+v calls=%d", replay, len(dispatch.calls))
	}
	if got := doJSON(mux, http.MethodPatch, prefix+"/sets/legacy/assets/"+asset.ID, []byte(`{"label":"修改后","description":"修改后的描述"}`)); got.Code != http.StatusOK {
		t.Fatalf("edit asset: %d %s", got.Code, got.Body.String())
	}
	history := videoFlowReceipt(t, doJSON(mux, http.MethodGet, prefix+"/generations/"+first.GenerationID+"/input-snapshot", nil))
	if history.Inputs.AssetSnapshots[0].Label != "角色新名" || history.Inputs.AssetSnapshots[0].Description != "新描述" {
		t.Fatalf("snapshot changed: %+v", history.Inputs.AssetSnapshots)
	}
	if got := doJSON(mux, http.MethodPost, prefix+"/generations/"+first.GenerationID+"/abandon", nil); got.Code != http.StatusOK {
		t.Fatalf("abandon: %d %s", got.Code, got.Body.String())
	}
	if _, err := db.Exec(`UPDATE juhe_business.playground_video_shots SET draft_input='{}' WHERE system_account_id='sys_user_1' AND id=$1`, first.ShotID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE juhe_business.playground_video_generations SET status='completed' WHERE system_account_id='sys_user_1' AND id=$1`, first.GenerationID); err != nil {
		t.Fatal(err)
	}
	if got := doJSON(mux, http.MethodDelete, prefix+"/sets/legacy/assets/"+asset.ID, nil); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "镜头 1") || !strings.Contains(got.Body.String(), "V1") {
		t.Fatalf("referenced historical asset: %d %s", got.Code, got.Body.String())
	}
	var archived bool
	if err := db.QueryRow(`SELECT archived FROM juhe_business.playground_video_assets WHERE system_account_id='sys_user_1' AND id=$1`, asset.ID).Scan(&archived); err != nil || archived {
		t.Fatalf("referenced asset should remain available: %v %v", archived, err)
	}
	assets, err := deps.VideoAssets.ListVideoWorkbenchAssets(context.Background(), "sys_user_1", "legacy")
	if err != nil || len(assets) != 1 {
		t.Fatalf("referenced asset listed: %+v %v", assets, err)
	}
	unused, err := deps.VideoAssets.UploadVideoWorkbenchAsset(context.Background(), "sys_user_1", "legacy", "未引用", "测试", "b.png", "image/png", pngOnePixel)
	if err != nil {
		t.Fatal(err)
	}
	if got := doJSON(mux, http.MethodDelete, prefix+"/sets/legacy/assets/"+unused.ID, nil); got.Code != http.StatusNoContent {
		t.Fatalf("delete unreferenced asset: %d %s", got.Code, got.Body.String())
	}
}

func newVideoWorkbenchFlowRoutes(t *testing.T, dispatch *mockDispatch) (*http.ServeMux, *Deps) {
	t.Helper()
	db := newVideoWorkbenchFlowPG(t)
	deps := &Deps{VideoWorkbench: NewPGVideoWorkbenchStore(db), VideoAssets: NewPGVideoWorkbenchAssetStore(db), Dispatch: dispatch, KeyModels: &mockKeyModels{rows: map[string][]KeyModelRow{
		"key_1": {{ModelID: "doubao-seedance-2-5-260628", Kind: KindVideo, ProviderCode: "volcengine"}},
	}}}
	mux, _ := newTestRoutes(deps)
	return mux, deps
}

func videoFlowReceipt(t *testing.T, response *httptest.ResponseRecorder) videoWorkbenchGenerationDTO {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("receipt: %d %s", response.Code, response.Body.String())
	}
	var envelope struct {
		Data videoWorkbenchGenerationDTO `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Data.GenerationID == "" {
		t.Fatalf("receipt: %s, %v", response.Body.String(), err)
	}
	return envelope.Data
}

func videoFlowRequest(t *testing.T, id, setID string, input VideoWorkbenchInput) []byte {
	t.Helper()
	input.APIKeyID = "key_1"
	input.ModelID = "doubao-seedance-2-5-260628"
	input.PromptParts = []VideoWorkbenchPromptPart{{Type: "text", Text: "一只猫漫步"}}
	raw, err := json.Marshal(videoWorkbenchCreateRequest{RequestID: id, SetID: setID, VideoWorkbenchInput: input})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestVideoWorkbenchHTTPAudioRolesPG(t *testing.T) {
	dispatch := &mockDispatch{script: []scriptedResponse{{Body: []byte(`{"task_id":"audio_job"}`)}}}
	mux, deps := newVideoWorkbenchFlowRoutes(t, dispatch)
	set, err := deps.VideoWorkbench.CreateSet(context.Background(), "sys_user_1", "音频测试", "描述", "剧本", "key_1")
	if err != nil {
		t.Fatal(err)
	}
	reference := videoWorkbenchTestWAV(48000)
	offline := videoWorkbenchTestWAV(64000)
	refAsset, err := deps.VideoAssets.UploadVideoWorkbenchAsset(context.Background(), "sys_user_1", set.ID, "参考音频", "描述", "ref.wav", "audio/wav", reference)
	if err != nil {
		t.Fatal(err)
	}
	unusedAsset, err := deps.VideoAssets.UploadVideoWorkbenchAsset(context.Background(), "sys_user_1", set.ID, "未使用音频", "描述", "unused.wav", "audio/wav", offline)
	if err != nil {
		t.Fatal(err)
	}
	noAudio := false
	input := VideoWorkbenchInput{Params: VideoWorkbenchParams{Duration: 5, AspectRatio: "16:9", Resolution: "720p", Audio: &noAudio}, Inputs: VideoWorkbenchMedia{ReferenceAudioAssetIDs: []string{refAsset.ID}}}
	body := videoFlowRequest(t, "44444444-4444-4444-8444-444444444444", set.ID, input)
	receipt := videoFlowReceipt(t, doJSON(mux, http.MethodPost, "/__aisys__/api/playground/videos/start", body))
	if len(dispatch.calls) != 1 {
		t.Fatalf("dispatches = %d", len(dispatch.calls))
	}
	var outbound struct {
		Audio  *bool                        `json:"audio"`
		Audios []struct{ Role, URL string } `json:"input_audios"`
	}
	if err := json.Unmarshal(dispatch.calls[0].Request.Body, &outbound); err != nil {
		t.Fatal(err)
	}
	if outbound.Audio == nil || *outbound.Audio || len(outbound.Audios) != 1 || outbound.Audios[0].Role != "reference_audio" || outbound.Audios[0].URL != "data:audio/wav;base64,"+base64.StdEncoding.EncodeToString(reference) {
		t.Fatalf("audio dispatch: %+v", outbound)
	}
	if len(receipt.Inputs.Inputs.ReferenceAudioAssetIDs) != 1 || receipt.Inputs.Inputs.ReferenceAudioAssetIDs[0] != refAsset.ID {
		t.Fatalf("reference audio snapshot: %+v", receipt.Inputs.Inputs)
	}
	for _, snapshot := range receipt.Inputs.AssetSnapshots {
		if snapshot.ID == unusedAsset.ID {
			t.Fatalf("unused audio must not enter the generation snapshot: %+v", receipt.Inputs.AssetSnapshots)
		}
	}
}

func TestVideoWorkbenchHTTPTailContinuationPG(t *testing.T) {
	makeTail := func(value uint8) []byte {
		t.Helper()
		var encoded bytes.Buffer
		frame := image.NewGray(image.Rect(0, 0, 16, 9))
		frame.SetGray(0, 0, color.Gray{Y: value})
		if err := png.Encode(&encoded, frame); err != nil {
			t.Fatal(err)
		}
		return encoded.Bytes()
	}
	tailA, tailB := makeTail(42), makeTail(84)
	dispatch := &mockDispatch{script: []scriptedResponse{
		{Body: []byte(`{"task_id":"tail_job_a"}`)}, {Body: []byte(`{"status":"completed"}`)}, {Body: tailA},
		{Header: http.Header{"Content-Type": []string{"video/mp4"}}, Body: mockupstream.PlayableMP4Payload()},
		{Body: []byte(`{"task_id":"tail_job_b"}`)}, {Body: []byte(`{"status":"completed"}`)}, {Body: tailB},
		{Header: http.Header{"Content-Type": []string{"video/mp4"}}, Body: mockupstream.PlayableMP4Payload()},
		{Body: []byte(`{"task_id":"continued_job"}`)},
	}}
	mux, deps := newVideoWorkbenchFlowRoutes(t, dispatch)
	const prefix = "/__aisys__/api/playground/videos"
	params := VideoWorkbenchParams{Duration: 5, AspectRatio: "16:9", Resolution: "720p", ReturnLastFrame: true}
	set, err := deps.VideoWorkbench.CreateSet(context.Background(), "sys_user_1", "集", "描述", "剧本", "key_1")
	if err != nil {
		t.Fatal(err)
	}
	bodyA := videoFlowRequest(t, "55555555-5555-4555-8555-555555555555", set.ID, VideoWorkbenchInput{Params: params})
	a := videoFlowReceipt(t, doJSON(mux, http.MethodPost, prefix+"/start", bodyA))
	a = videoFlowReceipt(t, doJSON(mux, http.MethodGet, prefix+"/generations/"+a.GenerationID, nil))
	if a.Status != "completed" || a.LastFrameURL == "" {
		t.Fatalf("first tail: %+v", a)
	}
	bodyB := videoFlowRequest(t, "66666666-6666-4666-8666-666666666666", a.SetID, VideoWorkbenchInput{Params: params})
	b := videoFlowReceipt(t, doJSON(mux, http.MethodPost, prefix+"/start", bodyB))
	b = videoFlowReceipt(t, doJSON(mux, http.MethodGet, prefix+"/generations/"+b.GenerationID, nil))
	if b.LastFrameURL == "" {
		t.Fatalf("second tail: %+v", b)
	}
	read := doJSON(mux, http.MethodGet, prefix+"/generations/"+a.GenerationID+"/last-frame", nil)
	if read.Code != http.StatusOK || !bytes.Equal(read.Body.Bytes(), tailA) {
		t.Fatalf("cached tail: %d %q", read.Code, read.Body.Bytes())
	}
	foreign, err := deps.VideoWorkbench.CreateSet(context.Background(), "sys_user_1", "其他集", "描述", "剧本", "key_1")
	if err != nil {
		t.Fatal(err)
	}
	frame := &VideoWorkbenchFirstFrame{Source: "generation_last_frame", SourceGenerationID: a.GenerationID}
	foreignBody := videoFlowRequest(t, "77777777-7777-4777-8777-777777777777", foreign.ID, VideoWorkbenchInput{Inputs: VideoWorkbenchMedia{FirstFrame: frame}})
	if response := doJSON(mux, http.MethodPost, prefix+"/start", foreignBody); response.Code != http.StatusNotFound || len(dispatch.calls) != 8 {
		t.Fatalf("cross-set tail: %d %s, calls=%d", response.Code, response.Body.String(), len(dispatch.calls))
	}
	continuation := videoFlowRequest(t, "88888888-8888-4888-8888-888888888888", a.SetID, VideoWorkbenchInput{Inputs: VideoWorkbenchMedia{FirstFrame: frame}})
	videoFlowReceipt(t, doJSON(mux, http.MethodPost, prefix+"/start", continuation))
	var outbound struct {
		Mode   string                       `json:"input_mode"`
		Images []struct{ Role, URL string } `json:"input_images"`
	}
	if err := json.Unmarshal(dispatch.calls[8].Request.Body, &outbound); err != nil {
		t.Fatal(err)
	}
	if outbound.Mode != "first_frame" || len(outbound.Images) != 1 || outbound.Images[0].Role != "first_frame" || outbound.Images[0].URL != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(tailA) {
		t.Fatalf("continuation dispatch: %+v", outbound)
	}
}

func TestVideoWorkbenchSequentialTailUploadPG(t *testing.T) {
	dispatch := &mockDispatch{script: []scriptedResponse{
		{Body: []byte(`{"task_id":"ordered_job_1"}`)},
		{Body: []byte(`{"status":"completed"}`)},
		{Body: pngOnePixel[:12]},
		{Header: http.Header{"Content-Type": []string{"video/mp4"}}, Body: mockupstream.PlayableMP4Payload()},
		{Body: []byte(`{"task_id":"ordered_job_2"}`)},
		{Body: []byte(`{"status":"cancelled","provider_confirmed":false}`)},
	}}
	mux, deps := newVideoWorkbenchFlowRoutes(t, dispatch)
	const prefix = "/__aisys__/api/playground/videos"
	ctx := context.Background()
	const viewer = "sys_user_1"
	const model = "doubao-seedance-2-0-260128"
	keyModels := deps.KeyModels.(*mockKeyModels)
	keyModels.rows["key_1"] = append(keyModels.rows["key_1"], KeyModelRow{ModelID: model, Kind: KindVideo, ProviderCode: "volcengine"})
	settings := &VideoWorkbenchGenerationSettings{VideoModelID: model, AspectRatio: "16:9", Resolution: "720p"}
	set, err := deps.VideoWorkbench.CreateSet(ctx, viewer, "集", "描述", "剧本", "key_1", settings)
	if err != nil {
		t.Fatal(err)
	}
	input := VideoWorkbenchInput{APIKeyID: "key_1", ModelID: model, PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "继续向前走"}}, Params: VideoWorkbenchParams{Duration: 5}}
	shots := make([]VideoWorkbenchShot, 3)
	for i := range shots {
		shots[i], err = deps.VideoWorkbench.CreateShot(ctx, viewer, set.ID, input)
		if err != nil {
			t.Fatal(err)
		}
	}
	generate := func(shot VideoWorkbenchShot, requestID string) *httptest.ResponseRecorder {
		return doJSON(mux, http.MethodPost, prefix+"/shots/"+shot.ID+"/generate", []byte(`{"requestId":"`+requestID+`","versionId":"`+shot.PreferredGenerationID+`"}`))
	}
	const req1 = "55555555-5555-4555-8555-555555555555"
	const req2 = "66666666-6666-4666-8666-666666666666"
	const req3 = "77777777-7777-4777-8777-777777777777"
	assertConflict := func(response *httptest.ResponseRecorder, code string, calls int) {
		t.Helper()
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), code) || len(dispatch.calls) != calls {
			t.Fatalf("wanted %s before dispatch: %d %s calls=%d", code, response.Code, response.Body.String(), len(dispatch.calls))
		}
	}
	assertConflict(generate(shots[1], req2), "playground_previous_shot_incomplete", 0)
	first := videoFlowReceipt(t, generate(shots[0], req1))
	assertConflict(generate(shots[1], req2), "playground_previous_shot_incomplete", 1)
	path := prefix + "/generations/" + first.GenerationID
	first = videoFlowReceipt(t, doJSON(mux, http.MethodGet, path, nil))
	if first.Status != "completed" || !first.TailFramePending || !first.Inputs.Params.ReturnLastFrame {
		t.Fatalf("missing tail after successful video: %+v", first)
	}
	assertConflict(generate(shots[1], req2), "playground_previous_shot_tail_pending", 4)
	staleConfirmation := []byte(`{"requestId":"` + req2 + `","versionId":"` + shots[1].PreferredGenerationID + `","expectedPreviousGenerationId":"previous-version"}`)
	assertConflict(doJSON(mux, http.MethodPost, prefix+"/shots/"+shots[1].ID+"/generate", staleConfirmation), "playground_previous_shot_changed", 4)

	var tail, form bytes.Buffer
	if err := png.Encode(&tail, image.NewRGBA(image.Rect(0, 0, 160, 90))); err != nil {
		t.Fatal(err)
	}
	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("file", "tail.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(tail.Bytes())
	_ = writer.Close()
	upload := httptest.NewRequest(http.MethodPost, path+"/last-frame", &form)
	upload.Header.Set("Content-Type", writer.FormDataContentType())
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, upload)
	first = videoFlowReceipt(t, response)
	if first.TailFramePending || first.LastFrameURL == "" {
		t.Fatalf("tail upload did not resolve completion: %+v", first)
	}
	second := videoFlowReceipt(t, generate(shots[1], req2))
	if second.Inputs.Inputs.FirstFrame == nil || second.Inputs.Inputs.FirstFrame.SourceGenerationID != first.GenerationID {
		t.Fatalf("continuation snapshot: %+v", second.Inputs)
	}
	var outbound struct {
		Images []struct{ Role, URL string } `json:"input_images"`
	}
	if err := json.Unmarshal(dispatch.calls[4].Request.Body, &outbound); err != nil || len(outbound.Images) != 1 || outbound.Images[0].Role != "first_frame" || outbound.Images[0].URL != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(tail.Bytes()) {
		t.Fatalf("continuation dispatch: %+v %v", outbound, err)
	}
	assertConflict(generate(shots[2], req3), "playground_previous_shot_incomplete", 5)
	version, err := deps.VideoWorkbench.CreateVideoVersion(ctx, viewer, shots[0].ID, "draft-retry", "hash", input)
	if err != nil {
		t.Fatal(err)
	}
	shots[0].PreferredGenerationID = version.ID
	assertConflict(generate(shots[0], "88888888-8888-4888-8888-888888888888"), "playground_video_in_use", 5)
	assertConflict(doJSON(mux, http.MethodPost, prefix+"/generations/"+second.GenerationID+"/stop", nil), "playground_cancel_unconfirmed", 6)
	assertConflict(generate(shots[0], "88888888-8888-4888-8888-888888888888"), "playground_video_in_use", 6)
}

// T282 回正：submission_unknown 没有可等待取消确认的上游任务，设计状态机允许
// 用户确认后放弃本地跟踪；序列集 409 门只拦存在上游任务的 queued/running。
func TestVideoWorkbenchAbandonUnknownOnSequenceSetPG(t *testing.T) {
	dispatch := &mockDispatch{script: []scriptedResponse{
		{Status: http.StatusServiceUnavailable, Body: []byte(`unavailable`)},
		{Body: []byte(`{"task_id":"video_job_gate"}`)},
	}}
	mux, deps := newVideoWorkbenchFlowRoutes(t, dispatch)
	const prefix = "/__aisys__/api/playground/videos"
	ctx := context.Background()
	const viewer = "sys_user_1"
	const model = "doubao-seedance-2-0-260128"
	keyModels := deps.KeyModels.(*mockKeyModels)
	keyModels.rows["key_1"] = append(keyModels.rows["key_1"], KeyModelRow{ModelID: model, Kind: KindVideo, ProviderCode: "volcengine"})
	settings := &VideoWorkbenchGenerationSettings{VideoModelID: model, AspectRatio: "16:9", Resolution: "720p"}
	input := VideoWorkbenchInput{APIKeyID: "key_1", ModelID: model, PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "未知受理"}}, Params: VideoWorkbenchParams{Duration: 5}}
	newSettingsShot := func(name, requestID string) videoWorkbenchGenerationDTO {
		t.Helper()
		set, err := deps.VideoWorkbench.CreateSet(ctx, viewer, name, "描述", "剧本", "key_1", settings)
		if err != nil {
			t.Fatal(err)
		}
		shot, err := deps.VideoWorkbench.CreateShot(ctx, viewer, set.ID, input)
		if err != nil {
			t.Fatal(err)
		}
		return videoFlowReceipt(t, doJSON(mux, http.MethodPost, prefix+"/shots/"+shot.ID+"/generate", []byte(`{"requestId":"`+requestID+`","versionId":"`+shot.PreferredGenerationID+`"}`)))
	}
	unknown := newSettingsShot("未知受理", "99999999-9999-4999-8999-999999999999")
	if unknown.Status != "submission_unknown" {
		t.Fatalf("dispatch failure status: %s (%s)", unknown.Status, unknown.Message)
	}
	abandoned := doJSON(mux, http.MethodPost, prefix+"/generations/"+unknown.GenerationID+"/abandon", nil)
	if abandoned.Code != http.StatusOK || !strings.Contains(abandoned.Body.String(), `"status":"abandoned"`) {
		t.Fatalf("abandon submission_unknown on sequence set: %d %s", abandoned.Code, abandoned.Body.String())
	}
	queued := newSettingsShot("排队门", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	if queued.Status != "queued" {
		t.Fatalf("queued dispatch status: %s", queued.Status)
	}
	if gate := doJSON(mux, http.MethodPost, prefix+"/generations/"+queued.GenerationID+"/abandon", nil); gate.Code != http.StatusConflict || !strings.Contains(gate.Body.String(), "playground_cancel_unconfirmed") {
		t.Fatalf("abandon queued on sequence set must stay gated: %d %s", gate.Code, gate.Body.String())
	}
}

func TestVideoWorkbenchAutomaticFirstFrameCompatibility(t *testing.T) {
	model, _ := workbenchModelCapability("doubao-seedance-2-0-260128")
	input := VideoWorkbenchInput{Params: VideoWorkbenchParams{AspectRatio: "16:9"}}
	if !usesAutomaticWorkbenchFirstFrame(input, model) {
		t.Fatal("compatible input must use the previous frame")
	}
	for _, media := range []VideoWorkbenchMedia{
		{IndependentOpening: true},
		{ReferenceAssetIDs: []string{"reference"}},
		{ReferenceAudioAssetIDs: []string{"audio"}},
		{FirstFrame: &VideoWorkbenchFirstFrame{Source: "asset", AssetID: "opening"}},
	} {
		input.Inputs = media
		if usesAutomaticWorkbenchFirstFrame(input, model) {
			t.Fatalf("must keep independent inputs: %+v", media)
		}
	}
	input.Inputs = VideoWorkbenchMedia{}
	fixedIncompatible, _ := workbenchModelCapability("doubao-seedance-2-5-260628")
	if usesAutomaticWorkbenchFirstFrame(input, fixedIncompatible) || usesAutomaticWorkbenchFirstFrame(input, videoWorkbenchModel{}) {
		t.Fatal("must respect model and fixed aspect ratio limitations")
	}
}

func TestVideoWorkbenchHTTPCancelAndDeletedReplayPG(t *testing.T) {
	tests := []struct {
		name, cancelBody string
		confirmed        bool
	}{
		{"unconfirmed", `{"status":"cancelled","provider_confirmed":false}`, false},
		{"confirmed", `{"status":"cancelled","provider_confirmed":true}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dispatch := &mockDispatch{script: []scriptedResponse{{Body: []byte(`{"task_id":"cancel_job"}`)}, {Body: []byte(tt.cancelBody)}}}
			mux, deps := newVideoWorkbenchFlowRoutes(t, dispatch)
			const prefix = "/__aisys__/api/playground/videos"
			set, err := deps.VideoWorkbench.CreateSet(context.Background(), "sys_user_1", "集", "描述", "剧本", "key_1")
			if err != nil {
				t.Fatal(err)
			}
			body := videoFlowRequest(t, "99999999-9999-4999-8999-999999999999", set.ID, VideoWorkbenchInput{})
			receipt := videoFlowReceipt(t, doJSON(mux, http.MethodPost, prefix+"/start", body))
			cancel := doJSON(mux, http.MethodPost, prefix+"/generations/"+receipt.GenerationID+"/cancel", nil)
			stored, err := deps.VideoWorkbench.GetGeneration(context.Background(), "sys_user_1", receipt.GenerationID)
			if err != nil {
				t.Fatal(err)
			}
			if !tt.confirmed {
				if cancel.Code != http.StatusConflict || stored.Status != "queued" {
					t.Fatalf("unconfirmed cancellation: %d %s, stored=%s", cancel.Code, cancel.Body.String(), stored.Status)
				}
				return
			}
			if cancel.Code != http.StatusOK || stored.Status != "cancelled" {
				t.Fatalf("confirmed cancellation: %d %s, stored=%s", cancel.Code, cancel.Body.String(), stored.Status)
			}
			deleted := doJSON(mux, http.MethodDelete, prefix+"/shots/"+receipt.ShotID, nil)
			if deleted.Code != http.StatusNoContent {
				t.Fatalf("delete: %d %s", deleted.Code, deleted.Body.String())
			}
			replay := doJSON(mux, http.MethodPost, prefix+"/start", body)
			if replay.Code != http.StatusGone || len(dispatch.calls) != 2 {
				t.Fatalf("deleted replay: %d %s, calls=%d", replay.Code, replay.Body.String(), len(dispatch.calls))
			}
		})
	}
}
