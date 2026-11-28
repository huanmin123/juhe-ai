package playground

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

func TestWorkbenchDeliveryHeaderAndNames(t *testing.T) {
	if got := http.DetectContentType(mockupstream.PlayableMP4Payload()); got != "video/mp4" {
		t.Fatalf("MP4 sample detected as %q", got)
	}
	for _, value := range []string{"text/html", "video/mp4; bad", "", strings.Repeat("a", 129)} {
		if _, err := videoWorkbenchArtifactMIME(value); !errors.Is(err, ErrVideoWorkbenchArtifactInvalid) {
			t.Fatalf("MIME %q accepted: %v", value, err)
		}
	}
	if got, err := videoWorkbenchArtifactMIME("video/mp4; charset=binary"); err != nil || got != "video/mp4" {
		t.Fatalf("MIME = %q, %v", got, err)
	}
	for _, value := range []string{"-1", "invalid", "999999999999999999999"} {
		if _, err := videoWorkbenchArtifactLength(value); !errors.Is(err, ErrVideoWorkbenchArtifactInvalid) {
			t.Fatalf("length %q accepted: %v", value, err)
		}
	}
	if got := safeExportName("../../甲\\乙\x00"); strings.ContainsAny(got, `/\\`) || got == "." || got == ".." {
		t.Fatalf("unsafe name: %q", got)
	}
	var output bytes.Buffer
	limited := &limitedWorkbenchWriter{dst: &output, remaining: 3}
	if _, err := limited.Write([]byte("four")); !errors.Is(err, ErrVideoWorkbenchArtifactTooLarge) || output.Len() != 0 {
		t.Fatalf("limit not enforced: %v %q", err, output.String())
	}
}

func TestWorkbenchDeliveryArchivePG(t *testing.T) {
	db := newVideoWorkbenchFlowPG(t)
	ctx := context.Background()
	statements := []string{
		`ALTER TABLE juhe_business.playground_video_shots ADD COLUMN IF NOT EXISTS preferred_generation_id text NOT NULL DEFAULT ''`,
		`ALTER TABLE juhe_business.playground_video_generations ADD COLUMN IF NOT EXISTS input_tail_mime text NOT NULL DEFAULT ''`,
		`ALTER TABLE juhe_business.playground_video_generations ADD COLUMN IF NOT EXISTS input_tail_data bytea NOT NULL DEFAULT ''::bytea`,
		`CREATE TABLE IF NOT EXISTS juhe_business.playground_video_artifacts (system_account_id text NOT NULL,generation_id text NOT NULL,set_id text NOT NULL,shot_id text NOT NULL,mime_type text NOT NULL,byte_size bigint NOT NULL,checksum text NOT NULL,chunk_count integer NOT NULL,created_at bigint NOT NULL,input_tail_mime text NOT NULL DEFAULT '',input_tail_data bytea NOT NULL DEFAULT ''::bytea,PRIMARY KEY(system_account_id,generation_id),FOREIGN KEY(system_account_id,generation_id) REFERENCES juhe_business.playground_video_generations(system_account_id,id) ON DELETE CASCADE)`,
		`CREATE TABLE IF NOT EXISTS juhe_business.playground_video_artifact_chunks (system_account_id text NOT NULL,generation_id text NOT NULL,chunk_index integer NOT NULL,data bytea NOT NULL,PRIMARY KEY(system_account_id,generation_id,chunk_index),FOREIGN KEY(system_account_id,generation_id) REFERENCES juhe_business.playground_video_artifacts(system_account_id,generation_id) ON DELETE CASCADE)`,
		`INSERT INTO juhe_business.playground_video_sets (system_account_id,id,name,created_at,updated_at) VALUES ('owner','set1','集',1,1)`,
		`INSERT INTO juhe_business.playground_video_shots (system_account_id,id,set_id,sort_index,draft_input,created_at,updated_at) VALUES ('owner','shot1','set1',0,'{}',1,1),('owner','shot2','set1',1,'{}',1,1)`,
		`INSERT INTO juhe_business.playground_video_generations (system_account_id,id,set_id,shot_id,attempt_no,request_id,request_hash,request_snapshot_json,status,media_job_id,created_at,updated_at) VALUES ('owner','gen1','set1','shot1',1,'req','hash','{}','completed','job1',1,1)`,
	}
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	store := NewPGVideoWorkbenchStore(db)
	g := VideoWorkbenchGeneration{ID: "gen1", ViewerID: "owner", SetID: "set1", ShotID: "shot1", Status: "completed", MediaJobID: "job1"}
	payload := append(mockupstream.PlayableMP4Payload(), bytes.Repeat([]byte("x"), int(videoWorkbenchArtifactChunkBytes))...)
	if _, err := store.archiveVideoWorkbenchArtifact(ctx, "owner", g, bytes.NewReader(payload), "video/mp4", int64(len(payload)+1)); !errors.Is(err, ErrVideoWorkbenchArtifactInvalid) {
		t.Fatalf("truncated length: %v", err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.playground_video_artifacts`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("incomplete archive visible: count=%d err=%v", count, err)
	}
	artifact, err := store.archiveVideoWorkbenchArtifact(ctx, "owner", g, bytes.NewReader(payload), "video/mp4", int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload)
	if artifact.ChunkCount < 2 || artifact.Checksum != hex.EncodeToString(digest[:]) {
		t.Fatalf("artifact: %+v", artifact)
	}
	reader, _, err := store.openVideoWorkbenchArtifact(ctx, "owner", "gen1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("read mismatch: %v", err)
	}
	if _, _, err := store.openVideoWorkbenchArtifact(ctx, "other", "gen1"); !errors.Is(err, ErrVideoWorkbenchArtifactNotFound) {
		t.Fatalf("cross-owner read: %v", err)
	}
	if err := store.SetPreferredGeneration(ctx, "owner", "shot2", "gen1"); !errors.Is(err, ErrVideoWorkbenchPreferredInvalid) {
		t.Fatalf("cross-shot preferred: %v", err)
	}
	if err := store.SetPreferredGeneration(ctx, "owner", "shot1", "gen1"); err != nil {
		t.Fatal(err)
	}
	if id, err := store.PreferredGenerationID(ctx, "owner", "shot1"); err != nil || id != "gen1" {
		t.Fatalf("preferred: %q %v", id, err)
	}
	if err := store.SetPreferredGeneration(ctx, "owner", "shot1", ""); err != nil {
		t.Fatal(err)
	}
	if id, err := store.PreferredGenerationID(ctx, "owner", "shot1"); err != nil || id != "" {
		t.Fatalf("clear preferred: %q %v", id, err)
	}
	// The child keeps the exact consumed frame after the source has expired.
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.playground_video_generations (system_account_id,id,set_id,shot_id,attempt_no,request_id,request_hash,request_snapshot_json,status,media_job_id,created_at,updated_at,input_tail_mime,input_tail_data) VALUES ('owner','gen2','set1','shot2',1,'req2','hash2','{}','completed','job2',1,1,'image/png',$1)`, pngOnePixel); err != nil {
		t.Fatal(err)
	}
	g.ID, g.ShotID, g.MediaJobID = "gen2", "shot2", "job2"
	g.Input.Inputs.FirstFrame = &VideoWorkbenchFirstFrame{Source: "generation_last_frame", SourceGenerationID: "missing-source"}
	tailArtifact, err := store.archiveVideoWorkbenchArtifact(ctx, "owner", g, bytes.NewReader(payload), "video/mp4", int64(len(payload)))
	if err != nil || tailArtifact.InputTailMIME != "image/png" || !bytes.Equal(tailArtifact.InputTailData, pngOnePixel) {
		t.Fatalf("frozen input tail: %+v %v", tailArtifact, err)
	}
	g.Input.APIKeyID = "secret-key-id"
	g.Input.ModelID = "video-model"
	set := VideoWorkbenchSet{ID: "set1", Name: "测试集", Script: "剧本", Shots: []VideoWorkbenchShot{{ID: "shot2", Title: "雨夜", Generations: []VideoWorkbenchGeneration{g}}}}
	preview := VideoWorkbenchExportPreview{Ready: true, Shots: []VideoWorkbenchExportShot{{ShotID: "shot2", GenerationID: "gen2", Ready: true}}}
	var out bytes.Buffer
	rt := &playgroundRoutes{deps: &Deps{VideoWorkbench: store}}
	if err := rt.buildWorkbenchZIP(ctx, &out, "owner", set, preview); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte)
	for _, item := range z.File {
		reader, err := item.Open()
		if err != nil {
			t.Fatal(err)
		}
		files[item.Name], err = io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(files["测试集/001-雨夜/video.mp4"], payload) || !bytes.Equal(files["测试集/001-雨夜/assets/input-tail.png"], pngOnePixel) {
		t.Fatalf("ZIP payload missing: %v", files)
	}
	if bytes.Contains(files["测试集/001-雨夜/shot.json"], []byte("secret-key-id")) {
		t.Fatal("ZIP disclosed API Key ID")
	}
}
