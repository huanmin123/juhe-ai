package playground

import (
	"net/http"
	"testing"
)

func TestVideoWorkbenchMediaUnauthorizedDoesNotInvalidateSession(t *testing.T) {
	for _, test := range []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"gateway key rejected", `{"error":{"message":"API Key 无效","type":"invalid_request_error"}}`, http.StatusNotFound, codeKeyNotFound},
		{"explicit key code", `{"error":{"code":"invalid_api_key"}}`, http.StatusNotFound, codeKeyNotFound},
		{"other media auth error", `{"error":{"message":"media auth failed"}}`, http.StatusBadGateway, "playground_tracking_unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := workbenchMediaHTTPError("视频取回", http.StatusUnauthorized, []byte(test.body))
			if got.Status != test.status || got.Code != test.code {
				t.Fatalf("got %+v, want status=%d code=%s", got, test.status, test.code)
			}
		})
	}
}

func TestVideoWorkbenchCompilesTokensPerReferenceFamily(t *testing.T) {
	parts := []VideoWorkbenchPromptPart{
		{Type: "text", Text: "让 "},
		{Type: "asset", AssetID: "character"},
		{Type: "text", Text: " 在 "},
		{Type: "asset", AssetID: "street"},
		{Type: "text", Text: " 回望 "},
		{Type: "asset", AssetID: "character"},
	}
	categories := map[string]videoWorkbenchAssetReference{"character": {Category: "image"}, "street": {Category: "image"}}
	got, err := compileWorkbenchPrompt(parts, categories)
	if err != nil {
		t.Fatal(err)
	}
	if want := "让 @Image1 在 @Image2 回望 @Image1"; got.Text != want {
		t.Fatalf("compile = %q; want %q", got.Text, want)
	}
	if len(got.ImageIDs) != 2 || got.ImageIDs[0] != "character" || got.ImageIDs[1] != "street" {
		t.Fatalf("image ids = %v", got.ImageIDs)
	}
	if _, err := compileWorkbenchPrompt(parts, map[string]videoWorkbenchAssetReference{"street": {Category: "image"}}); err == nil {
		t.Fatal("removed character must not be rebound to another reference")
	}
}

func TestVideoWorkbenchCompilesImageAudioVideoIndependently(t *testing.T) {
	parts := []VideoWorkbenchPromptPart{
		{Type: "text", Text: "主角"},
		{Type: "asset", AssetID: "character"},
		{Type: "text", Text: "，旁白"},
		{Type: "asset", AssetID: "voice"},
		{Type: "text", Text: "，参考动作"},
		{Type: "video_url", URL: "https://example.com/action.mp4"},
		{Type: "text", Text: " 和 "},
		{Type: "asset", AssetID: "voice"},
	}
	categories := map[string]videoWorkbenchAssetReference{"character": {Category: "image"}, "voice": {Category: "audio"}}
	got, err := compileWorkbenchPrompt(parts, categories)
	if err != nil {
		t.Fatal(err)
	}
	if want := "主角@Image1，旁白@Audio1，参考动作@Video1 和 @Audio1"; got.Text != want {
		t.Fatalf("compile = %q; want %q", got.Text, want)
	}
	if len(got.ImageIDs) != 1 || len(got.AudioIDs) != 1 || len(got.VideoURLs) != 1 {
		t.Fatalf("compiled refs = %+v", got)
	}
}

func TestVideoWorkbenchCompilesVideoURLValidationAndLegacyReferences(t *testing.T) {
	parts := []VideoWorkbenchPromptPart{
		{Type: "text", Text: "动作参考"},
		{Type: "video_url", URL: "https://example.com/action.mp4"},
		{Type: "text", Text: " 再参考"},
		{Type: "video_url", URL: "https://example.com/action.mp4"},
	}
	got, err := compileWorkbenchPrompt(parts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "动作参考@Video1 再参考@Video1"; got.Text != want || len(got.VideoURLs) != 1 {
		t.Fatalf("compile = %q, urls = %v; want %q", got.Text, got.VideoURLs, want)
	}
	if _, err := compileWorkbenchPrompt([]VideoWorkbenchPromptPart{{Type: "video_url", URL: "ftp://example.com/a.mp4"}}, nil); err == nil {
		t.Fatal("non-http video URL must be rejected")
	}
	legacy := appendLegacyWorkbenchReferences(
		[]VideoWorkbenchPromptPart{{Type: "text", Text: "画面"}},
		[]string{"image"}, []string{"audio"}, []string{"https://example.com/v.mp4"},
	)
	compiled, err := compileWorkbenchPrompt(legacy, map[string]videoWorkbenchAssetReference{"image": {Category: "image"}, "audio": {Category: "audio"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "画面 @Image1 @Audio1 @Video1"; compiled.Text != want {
		t.Fatalf("legacy compile = %q; want %q", compiled.Text, want)
	}
	if len(compiled.ImageIDs) != 1 || len(compiled.AudioIDs) != 1 || len(compiled.VideoURLs) != 1 {
		t.Fatalf("legacy refs = %+v", compiled)
	}
}

func TestVideoWorkbenchCompilesVideoAssetReferences(t *testing.T) {
	parts := []VideoWorkbenchPromptPart{
		{Type: "text", Text: "动作参考"},
		{Type: "asset", AssetID: "action"},
		{Type: "text", Text: " 和 "},
		{Type: "asset", AssetID: "action"},
		{Type: "text", Text: "，再参考"},
		{Type: "asset", AssetID: "other"},
	}
	refs := map[string]videoWorkbenchAssetReference{
		"action": {Category: "video", URL: "https://example.com/action.mp4"},
		"other":  {Category: "video", URL: "https://example.com/other.mp4"},
	}
	got, err := compileWorkbenchPrompt(parts, refs)
	if err != nil {
		t.Fatal(err)
	}
	if want := "动作参考@Video1 和 @Video1，再参考@Video2"; got.Text != want {
		t.Fatalf("compile = %q; want %q", got.Text, want)
	}
	if len(got.VideoIDs) != 2 || len(got.VideoURLs) != 2 {
		t.Fatalf("video refs = %+v", got)
	}
	if got.VideoIDs[0] != "action" || got.VideoURLs[1] != "https://example.com/other.mp4" {
		t.Fatalf("video ids/urls = %v / %v", got.VideoIDs, got.VideoURLs)
	}
	mixed := append(append([]VideoWorkbenchPromptPart{}, parts[:3]...), VideoWorkbenchPromptPart{Type: "video_url", URL: "https://example.com/action.mp4"})
	mixedCompiled, err := compileWorkbenchPrompt(mixed, refs)
	if err != nil {
		t.Fatal(err)
	}
	if len(mixedCompiled.VideoURLs) != 1 || mixedCompiled.VideoIDs[0] != "action" {
		t.Fatalf("legacy URL reused by URL must dedupe: %+v", mixedCompiled)
	}
	if _, err := compileWorkbenchPrompt(parts[:2], map[string]videoWorkbenchAssetReference{"action": {Category: "video"}}); err == nil {
		t.Fatal("a video asset without an external URL must be rejected")
	}
}

func TestVideoWorkbenchRejectsLiteralReservedReference(t *testing.T) {
	parts := []VideoWorkbenchPromptPart{
		{Type: "text", Text: "保留 @Image1 文字"},
		{Type: "asset", AssetID: "street"},
	}
	if _, err := compileWorkbenchPrompt(parts, map[string]videoWorkbenchAssetReference{"street": {Category: "image"}}); err == nil {
		t.Fatal("a literal token must not accidentally reference an uploaded image")
	}
	text, err := compileWorkbenchPrompt(parts[:1], nil)
	if err != nil || text.Text != parts[0].Text {
		t.Fatalf("text-only prompt rejected: %q, %v", text.Text, err)
	}
}

func TestVideoWorkbenchMediaRoles(t *testing.T) {
	seedance20 := videoWorkbenchModel{
		MaxReferenceImages: 9, MaxReferenceAudios: 3, MaxReferenceVideos: 3,
		AudioReferenceRequiresImage: true, SupportsFirstFrame: true,
	}
	audio := VideoWorkbenchMedia{ReferenceAudioAssetIDs: []string{"audio"}}
	if validWorkbenchMedia(audio, seedance20) {
		t.Fatal("Seedance 2.0 must have a visual reference for reference audio")
	}
	audio.ReferenceAssetIDs = []string{"visual"}
	if !validWorkbenchMedia(audio, seedance20) {
		t.Fatal("reference image plus audio should be accepted")
	}
	videoAudio := VideoWorkbenchMedia{
		ReferenceAudioAssetIDs: []string{"audio"},
		ReferenceVideoURLs:     []string{"https://example.com/action.mp4"},
	}
	if !validWorkbenchMedia(videoAudio, seedance20) {
		t.Fatal("reference video is a visual reference for audio")
	}
	duplicate := VideoWorkbenchMedia{ReferenceAssetIDs: []string{"asset"}, ReferenceAudioAssetIDs: []string{"asset"}}
	if validWorkbenchMedia(duplicate, seedance20) {
		t.Fatal("an asset cannot occupy both reference roles")
	}
	tooManyVideos := VideoWorkbenchMedia{ReferenceVideoURLs: []string{
		"https://example.com/1.mp4", "https://example.com/2.mp4",
		"https://example.com/3.mp4", "https://example.com/4.mp4",
	}}
	if validWorkbenchMedia(tooManyVideos, seedance20) {
		t.Fatal("the workbench caps reference videos at three")
	}
	frame := VideoWorkbenchMedia{
		FirstFrame: &VideoWorkbenchFirstFrame{Source: "generation_last_frame", SourceGenerationID: "generation"},
	}
	if !validWorkbenchMedia(frame, seedance20) {
		t.Fatal("a fixed first frame alone should be accepted")
	}
	frame.ReferenceAssetIDs = []string{"visual"}
	if validWorkbenchMedia(frame, seedance20) {
		t.Fatal("first frame cannot be mixed with reference mode")
	}
	frame.ReferenceAssetIDs = nil
	frame.ReferenceVideoURLs = []string{"https://example.com/action.mp4"}
	if validWorkbenchMedia(frame, seedance20) {
		t.Fatal("first frame cannot be mixed with reference video")
	}
}
