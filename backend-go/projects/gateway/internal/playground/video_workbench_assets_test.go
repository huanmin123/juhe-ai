package playground

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

type rangeAssetStore struct {
	VideoWorkbenchAssetStore
	content *videoWorkbenchAssetContent
}

func (s rangeAssetStore) OpenVideoWorkbenchAsset(_ context.Context, viewerID, setID, assetID string) (*videoWorkbenchAssetContent, error) {
	if viewerID != "sys_user_1" || setID != "set" || assetID != "asset" {
		return nil, errVideoWorkbenchAssetNotFound
	}
	return s.content, nil
}

func TestVideoWorkbenchAssetContentSupportsMediaRanges(t *testing.T) {
	data := videoWorkbenchTestWAV(16000)
	mux, _ := newTestRoutes(&Deps{VideoAssets: rangeAssetStore{content: &videoWorkbenchAssetContent{Data: data, MimeType: "audio/wav", Filename: "录音.wav"}}})
	path := "/__aisys__/api/playground/videos/sets/set/assets/asset/content"
	for _, tc := range []struct {
		name, rangeHeader string
		wantCode          int
		wantBody          []byte
		wantRange         string
	}{
		{"full", "", http.StatusOK, data, ""},
		{"partial", "bytes=10-19", http.StatusPartialContent, data[10:20], "bytes 10-19/" + strconv.Itoa(len(data))},
		{"invalid", "bytes=999999-", http.StatusRequestedRangeNotSatisfiable, nil, "bytes */" + strconv.Itoa(len(data))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if tc.rangeHeader != "" {
				req.Header.Set("Range", tc.rangeHeader)
			}
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			if res.Code != tc.wantCode || (tc.wantBody != nil && !bytes.Equal(res.Body.Bytes(), tc.wantBody)) || res.Header().Get("Content-Range") != tc.wantRange {
				t.Fatalf("response: status=%d content-range=%q body-length=%d", res.Code, res.Header().Get("Content-Range"), res.Body.Len())
			}
			if tc.name == "full" && res.Header().Get("Content-Length") != strconv.Itoa(len(data)) {
				t.Fatalf("missing content length: %q", res.Header().Get("Content-Length"))
			}
		})
	}
	missing := doJSON(mux, http.MethodGet, "/__aisys__/api/playground/videos/sets/other/assets/asset/content", nil)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("cross-set content status=%d", missing.Code)
	}
}

func TestVideoWorkbenchVideoAssetCreate(t *testing.T) {
	store := &videoAssetCreateStore{}
	mux, _ := newTestRoutes(&Deps{VideoAssets: store})
	target := "/__aisys__/api/playground/videos/sets/set/assets/video"
	res := doJSON(mux, http.MethodPost, target, []byte(`{"label":"动作参考","description":"参考动作","url":"https://example.com/a.mp4"}`))
	if res.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", res.Code, res.Body.String())
	}
	if store.viewer != "sys_user_1" || store.setID != "set" || store.label != "动作参考" || store.description != "参考动作" || store.url != "https://example.com/a.mp4" {
		t.Fatalf("store args = %+v", store)
	}
	if !strings.Contains(res.Body.String(), `"category":"video"`) || !strings.Contains(res.Body.String(), `"contentUrl":"https://example.com/a.mp4"`) {
		t.Fatalf("response body = %s", res.Body.String())
	}
	bad := doJSON(mux, http.MethodPost, target, []byte(`{"label":"动作参考","description":"参考动作","url":"https://example.com/a.mp4","extra":true}`))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status=%d", bad.Code)
	}
}

type videoAssetCreateStore struct {
	VideoWorkbenchAssetStore
	viewer, setID, label, description, url string
}

func (s *videoAssetCreateStore) CreateVideoWorkbenchAssetFromURL(_ context.Context, viewerID, setID, label, description, rawURL string) (VideoWorkbenchAsset, error) {
	s.viewer, s.setID, s.label, s.description, s.url = viewerID, setID, label, description, rawURL
	return VideoWorkbenchAsset{ID: "asset_v", SetID: setID, Label: label, Description: description, Category: "video", ContentURL: rawURL}, nil
}

func TestVideoWorkbenchAssetDispositionSanitizesFilename(t *testing.T) {
	got := videoWorkbenchAssetDisposition("attachment", "../shot\r\nX-Injected: yes.png")
	if strings.ContainsAny(got, "\r\n") || !strings.HasPrefix(got, "attachment; filename") {
		t.Fatalf("disposition = %q", got)
	}
}

func TestVideoWorkbenchAssetDispositionUsesInlineByDefault(t *testing.T) {
	if got := videoWorkbenchAssetDisposition("inline", "frame.webp"); got != `inline; filename=frame.webp` {
		t.Fatalf("disposition = %q", got)
	}
}

func TestVideoWorkbenchAssetReferenceRoles(t *testing.T) {
	for name, input := range map[string]VideoWorkbenchInput{
		"snapshot":        {AssetSnapshots: []VideoWorkbenchAssetSnapshot{{ID: "asset"}}},
		"prompt":          {PromptParts: []VideoWorkbenchPromptPart{{Type: "asset", AssetID: "asset"}}},
		"image":           {Inputs: VideoWorkbenchMedia{ReferenceAssetIDs: []string{"asset"}}},
		"reference audio": {Inputs: VideoWorkbenchMedia{ReferenceAudioAssetIDs: []string{"asset"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if !videoWorkbenchInputReferencesAsset(input, "asset") || videoWorkbenchInputReferencesAsset(input, "other") {
				t.Fatal("素材引用识别不正确")
			}
		})
	}
}

func TestInspectVideoWorkbenchAssetAcceptsImagesAndParsesWAVAudio(t *testing.T) {
	imageCategory, imageMIME, imageDuration, err := inspectVideoWorkbenchAsset(pngOnePixel, "image/png")
	if err != nil || imageCategory != "image" || imageMIME != "image/png" || imageDuration != 0 {
		t.Fatalf("image inspection = (%q, %q, %d, %v)", imageCategory, imageMIME, imageDuration, err)
	}

	category, mimeType, duration, err := inspectVideoWorkbenchAsset(videoWorkbenchTestWAV(16000), "audio/wav")
	if err != nil || category != "audio" || mimeType != "audio/wav" || duration != 1000 {
		t.Fatalf("WAV inspection = (%q, %q, %d, %v), want audio/wav/1000ms", category, mimeType, duration, err)
	}
}

func TestInspectVideoWorkbenchAssetAcceptsMP3AndRejectsMIMEMismatch(t *testing.T) {
	category, mimeType, duration, err := inspectVideoWorkbenchAsset(videoWorkbenchTestMP3(), "audio/mpeg")
	if err != nil || category != "audio" || mimeType != "audio/mpeg" || duration <= 0 {
		t.Fatalf("MP3 inspection = (%q, %q, %d, %v)", category, mimeType, duration, err)
	}
	if _, _, _, err := inspectVideoWorkbenchAsset(videoWorkbenchTestWAV(16000), "audio/mpeg"); err == nil {
		t.Fatal("WAV bytes declared as MP3 must be rejected")
	}
	if _, _, _, err := inspectVideoWorkbenchAsset([]byte("not media"), "audio/wav"); err == nil {
		t.Fatal("invalid audio bytes must be rejected")
	}
}

func TestInspectVideoWorkbenchAudioEnforcesEightMiBLimit(t *testing.T) {
	data := videoWorkbenchTestWAV(videoWorkbenchAudioMaxBytes + 1 - 44)
	if _, _, _, err := inspectVideoWorkbenchAsset(data, "audio/wav"); err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Fatalf("oversized audio error = %v, want 8 MiB limit", err)
	}
}

func videoWorkbenchTestWAV(payloadSize int) []byte {
	data := make([]byte, 44+payloadSize)
	copy(data[0:4], "RIFF")
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(data)-8))
	copy(data[8:12], "WAVE")
	copy(data[12:16], "fmt ")
	binary.LittleEndian.PutUint32(data[16:20], 16)
	binary.LittleEndian.PutUint16(data[20:22], 1)
	binary.LittleEndian.PutUint16(data[22:24], 1)
	binary.LittleEndian.PutUint32(data[24:28], 8000)
	binary.LittleEndian.PutUint32(data[28:32], 16000)
	binary.LittleEndian.PutUint16(data[32:34], 2)
	binary.LittleEndian.PutUint16(data[34:36], 16)
	copy(data[36:40], "data")
	binary.LittleEndian.PutUint32(data[40:44], uint32(payloadSize))
	return data
}

func videoWorkbenchTestMP3() []byte {
	const frameBytes = 417 // MPEG-1 Layer III, 128 kbps, 44.1 kHz
	data := make([]byte, frameBytes*2)
	for offset := 0; offset < len(data); offset += frameBytes {
		copy(data[offset:offset+4], []byte{0xff, 0xfb, 0x90, 0x64})
	}
	return data
}
