package acceptance

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// Exercise the real refresh, deferred producer, blobs and search in a temporary
// dev database. Audit persistence and queries must work without a jobs worker.
func TestFullchainAuditSettings(t *testing.T) {
	requireFullchainGate(t)
	mock := newFullchainMockUpstream(t)
	gw := startGateway(t, gatewayEnvOptions{ChainEnabled: true})
	f := &fullchainFixture{t: t, gw: gw, admin: &acceptanceClient{t: t, http: gw.admin, baseURL: gw.baseURL}, mock: mock}
	f.raiseSystemAPIRateLimits()
	f.ensureProbeModelInCatalog()
	route := f.newRoute("T264", "normal", []fullchainGroupSpec{{accounts: []fullchainAccountSpec{{}}}}, nil, nil)

	const section = "/__aisys__/api/settings/sections/log-retention"
	const successLimit = "auditLogSuccessPayloadMaxBytes"
	const problemLimit = "auditLogProblemPayloadMaxBytes"
	read := func() map[string]any {
		_, result := f.admin.do(http.MethodGet, section, nil, wantStatus(http.StatusOK))
		values, _ := data(result)["values"].(map[string]any)
		return values
	}
	patch := func(values map[string]any) {
		t.Helper()
		f.admin.do(http.MethodPatch, section, values, wantStatus(http.StatusOK))
		got := read()
		for key, want := range values {
			if got[key] != want {
				t.Fatalf("%s: got %v want %v", key, got[key], want)
			}
		}
	}
	original := read()
	if original[successLimit] != float64(524288) || original[problemLimit] != float64(2097152) {
		t.Fatal("unexpected default audit limits")
	}
	f.admin.do(http.MethodPatch, section, map[string]any{successLimit: 0}, wantStatus(http.StatusBadRequest))
	seen := make(map[string]bool)
	send := func(body string, wantOK bool) fullchainAuditLog {
		t.Helper()
		response := f.chat(route.apiKey, body)
		if (response.Status == http.StatusOK) != wantOK {
			t.Fatalf("unexpected chat status %d", response.Status)
		}
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			for _, item := range f.findAuditLogs(route.apiKeyID) {
				id := str(item["id"])
				if !seen[id] {
					seen[id] = true
					detail := f.auditLogDetail(id)
					if detail.Success != wantOK {
						t.Fatal("audit result mismatch")
					}
					return detail
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("missing asynchronous audit log")
		return fullchainAuditLog{}
	}
	waitRefresh := func(predicate func(fullchainAuditLog) bool) {
		t.Helper()
		deadline := time.Now().Add(80 * time.Second)
		for time.Now().Before(deadline) {
			if predicate(send(chatBody(acceptanceModel, strings.Repeat("p", 5000)), true)) {
				return
			}
			time.Sleep(5 * time.Second)
		}
		t.Fatal("saved settings did not reach the capture path")
	}

	// Same-size synthetic ASCII with distinct markers in the middle.
	var pad strings.Builder
	for i := 0; i < 2048; i++ {
		fmt.Fprintf(&pad, "%x", sha256.Sum256([]byte(fmt.Sprint(i))))
	}
	check := func(marker string, limit int, wantOK bool) {
		t.Helper()
		body := chatBody(acceptanceModel, pad.String()+marker+pad.String())
		before := auditBlobBytes(t, gw.root)
		detail := send(body, wantOK)
		if limit == 0 {
			parts, _ := detail.Raw["payloads"].([]any)
			if len(parts) != 0 || len(detail.Attempts) != 0 || detail.Raw["sampleReason"] != "success_metadata_only" || detail.Raw["compressedPayloadBytes"] != float64(0) {
				t.Fatal("unsampled success retained detail")
			}
		} else {
			part := auditClientRequest(detail)
			if part == nil || len(detail.Attempts) == 0 {
				t.Fatal("missing sampled or problem detail")
			}
			_, result := f.admin.do(http.MethodGet, "/__aisys__/api/audit-logs/"+detail.ID+"/payloads/"+str(part["id"]), nil, wantStatus(http.StatusOK))
			stored := str(data(result)["bodyText"])
			if limit >= len(body) {
				if part["captureStatus"] != "complete" || stored != body {
					t.Fatalf("full payload mismatch: status=%v stored=%d expected=%d", part["captureStatus"], len(stored), len(body))
				}
			} else {
				var summary map[string]any
				if part["captureStatus"] != "summary_only" || json.Unmarshal([]byte(stored), &summary) != nil ||
					summary["originalSha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte(body))) || summary["originalSizeBytes"] != float64(len(body)) ||
					summary["fullBodyLimitBytes"] != float64(limit) || summary["omittedMiddleBytes"] != float64(len(body)-limit) || strings.Contains(stored, marker) {
					t.Fatalf("bad summary: status=%v size=%v limit=%v omitted=%v", part["captureStatus"], summary["originalSizeBytes"], summary["fullBodyLimitBytes"], summary["omittedMiddleBytes"])
				}
			}
		}
		// Wait for this record in the mirror before testing absence.
		hotBytes := auditHotBytes(t, gw.root, detail.ID)
		_, result := f.admin.do(http.MethodGet, "/__aisys__/api/audit-logs/search-hot?keywords="+marker, nil, wantStatus(http.StatusOK))
		scan := data(result)
		if scan["available"] != true || scan["truncated"] != false {
			t.Fatal("incomplete hot search")
		}
		items, _ := scan["items"].([]any)
		found := false
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if item["id"] == detail.ID {
				found = true
			}
		}
		if found != (limit >= len(body)) {
			t.Fatalf("hot search mismatch for %s, found=%t", marker, found)
		}
		added := auditBlobBytes(t, gw.root) - before
		if limit == 0 && added != 0 {
			t.Fatalf("unsampled success added %d blob bytes", added)
		}
		t.Logf("audit %s input=%d compressed=%v added=%d hot=%d", marker, len(body), detail.Raw["compressedPayloadBytes"], added, hotBytes)
	}
	check("T264FullBody", 524288, true)
	patch(map[string]any{successLimit: float64(4096), problemLimit: float64(8192)})
	waitRefresh(func(log fullchainAuditLog) bool { return auditClientRequest(log)["captureStatus"] == "summary_only" })
	check("T264ShortHit", 4096, true)
	patch(map[string]any{"auditLogSuccessSampleRate": float64(0), "auditLogSuccessRetentionDays": float64(0), "auditLogSuccessHotRetentionHours": float64(1)})
	waitRefresh(func(log fullchainAuditLog) bool { return log.Raw["sampleReason"] == "success_metadata_only" })
	check("T264Metadata", 0, true)
	mock.setDefault(route.upstreamKeys[0], platformmock.ScenarioStatus400)
	check("T264BadInput", 8192, false)
	patch(original)
}

// The isolated fixture is the only writer. A blob shared with an earlier
// request contributes to compressedPayloadBytes but adds no new file.
func auditBlobBytes(t *testing.T, root string) int64 {
	t.Helper()
	var total int64
	err := filepath.Walk(filepath.Join(root, "storage", "audit-blobs"), func(_ string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return total
}

func auditClientRequest(log fullchainAuditLog) map[string]any {
	parts, _ := log.Raw["payloads"].([]any)
	for _, raw := range parts {
		part, _ := raw.(map[string]any)
		if part["partType"] == "client_request" {
			return part
		}
	}
	return nil
}

func auditHotBytes(t *testing.T, root, id string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		paths, err := filepath.Glob(filepath.Join(root, "storage", "search-hot", "audit-hot-*.ndjson"))
		if err != nil {
			t.Fatal(err)
		}
		total := 0
		for _, path := range paths {
			contents, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range bytes.SplitAfter(contents, []byte("\n")) {
				var record struct {
					ID string `json:"auditLogId"`
				}
				if json.Unmarshal(line, &record) == nil && record.ID == id {
					total += len(line)
				}
			}
		}
		if total > 0 {
			return total
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("audit mirror missing")
	return 0
}
