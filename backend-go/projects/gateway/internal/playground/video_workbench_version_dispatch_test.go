package playground

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestVideoWorkbenchExplicitVersionDispatchAndStopPG(t *testing.T) {
	for _, providerConfirmed := range []bool{false, true} {
		name := "unconfirmed"
		wantStatus := "abandoned"
		cancelBody := `{"status":"cancelled","provider_confirmed":false}`
		if providerConfirmed {
			name = "confirmed"
			wantStatus = "cancelled"
			cancelBody = `{"status":"cancelled","provider_confirmed":true}`
		}
		t.Run(name, func(t *testing.T) {
			dispatch := &mockDispatch{script: []scriptedResponse{
				{Body: []byte(`{"task_id":"stop_job"}`)}, {Body: []byte(cancelBody)},
			}}
			mux, deps := newVideoWorkbenchFlowRoutes(t, dispatch)
			ctx := context.Background()
			set, err := deps.VideoWorkbench.CreateSet(ctx, "sys_user_1", "测试集", "描述", "剧本", "key_1")
			if err != nil {
				t.Fatal(err)
			}
			shot, err := deps.VideoWorkbench.CreateShot(ctx, "sys_user_1", set.ID, VideoWorkbenchInput{
				APIKeyID: "key_1",
				ModelID:  "doubao-seedance-2-5-260628",
				PromptParts: []VideoWorkbenchPromptPart{
					{Type: "text", Text: "使用冻结的提示词"},
				},
				Params: VideoWorkbenchParams{Duration: 5, AspectRatio: "16:9", Resolution: "720p"},
			})
			if err != nil {
				t.Fatal(err)
			}
			versions, err := deps.VideoWorkbench.listShotGenerations(ctx, "sys_user_1", shot.ID)
			if err != nil || len(versions) != 1 || versions[0].Status != "pending" {
				t.Fatalf("expected one pending V1: %+v (%v)", versions, err)
			}
			versionID := versions[0].ID
			const prefix = "/__aisys__/api/playground/videos"
			start := prefix + "/shots/" + shot.ID + "/generate"
			body, err := json.Marshal(videoWorkbenchCreateRequest{
				RequestID: "11111111-1111-4111-8111-111111111111",
				VersionID: versionID,
				VideoWorkbenchInput: VideoWorkbenchInput{
					PromptParts: []VideoWorkbenchPromptPart{{Type: "text", Text: "客户端试图覆盖"}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			receipt := videoFlowReceipt(t, doJSON(mux, http.MethodPost, start, body))
			if receipt.GenerationID != versionID || receipt.AttemptNo != 1 || receipt.Status != "queued" {
				t.Fatalf("invalid start receipt: %+v", receipt)
			}
			if len(dispatch.calls) != 1 || !strings.Contains(string(dispatch.calls[0].Request.Body), "使用冻结的提示词") {
				t.Fatalf("unexpected create dispatch: %+v", dispatch.calls)
			}
			stop := prefix + "/generations/" + versionID + "/stop"
			for range 2 {
				stopped := videoFlowReceipt(t, doJSON(mux, http.MethodPost, stop, nil))
				if stopped.Status != wantStatus || stopped.GenerationID != versionID {
					t.Fatalf("invalid stop receipt: %+v", stopped)
				}
			}
			replay := videoFlowReceipt(t, doJSON(mux, http.MethodPost, start, body))
			if replay.Status != wantStatus || replay.GenerationID != versionID || len(dispatch.calls) != 2 {
				t.Fatalf("replay restarted a terminal version: %+v, calls=%d", replay, len(dispatch.calls))
			}
			newRequest := strings.Replace(string(body), "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", 1)
			if res := doJSON(mux, http.MethodPost, start, []byte(newRequest)); res.Code != http.StatusConflict || len(dispatch.calls) != 2 {
				t.Fatalf("terminal version second start: %d %s", res.Code, res.Body.String())
			}
		})
	}
}
