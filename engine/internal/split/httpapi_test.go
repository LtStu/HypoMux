package split

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type apiEnvelope struct {
	OK      bool            `json:"ok"`
	Error   string          `json:"error"`
	Warning string          `json:"warning"`
	Status  json.RawMessage `json:"status"`
}

func callAPI(t *testing.T, method, url string, body any, withHeader bool) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if withHeader {
		request.Header.Set(RequestHeader, "1")
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("http %s %s: %v", method, url, err)
	}
	defer response.Body.Close()
	payload, _ := io.ReadAll(response.Body)
	return response, payload
}

func TestAPIGuardsAndState(t *testing.T) {
	svc, err := NewService(t.TempDir() + string([]byte{92}) + "config.json")
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	cfg := testConfig(t)
	if _, err := svc.ApplyConfig(cfg); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	server := httptest.NewServer(NewAPI(svc, nil))
	defer server.Close()

	response, payload := callAPI(t, http.MethodGet, server.URL+"/api/state", nil, false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("state status = %d body=%s", response.StatusCode, payload)
	}
	var status Status
	if err := json.Unmarshal(payload, &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Version != Version || status.Running {
		t.Fatalf("unexpected state: %+v", status)
	}

	// State-changing requests need the custom header to block cross-origin pages.
	response, _ = callAPI(t, http.MethodPost, server.URL+"/api/pause", map[string]bool{"paused": true}, false)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without header, got %d", response.StatusCode)
	}

	response, payload = callAPI(t, http.MethodPost, server.URL+"/api/pause", map[string]bool{"paused": true}, true)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("pause failed: %d %s", response.StatusCode, payload)
	}
	if !svc.Config().Paused {
		t.Fatalf("pause was not applied")
	}

	// Invalid configuration is rejected with a readable error.
	bad := svc.Config()
	bad.SOCKSPort = bad.HTTPPort
	response, payload = callAPI(t, http.MethodPost, server.URL+"/api/config", bad, true)
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(payload), "端口") {
		t.Fatalf("expected 400 for duplicate ports, got %d %s", response.StatusCode, payload)
	}

	// Start the proxy, then launch is allowed but reports a clear spawn error
	// for a non-existent executable instead of panicking.
	response, payload = callAPI(t, http.MethodPost, server.URL+"/api/server/start", nil, true)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("start failed: %d %s", response.StatusCode, payload)
	}
	if !svc.Running() {
		t.Fatalf("service should be running after start")
	}

	response, payload = callAPI(t, http.MethodGet, server.URL+"/api/launch/chrome", nil, false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("launch preview failed: %d %s", response.StatusCode, payload)
	}
	var spec LaunchSpec
	if err := json.Unmarshal(payload, &spec); err != nil || !strings.Contains(spec.Summary, "--proxy-server=http://127.0.0.1:") {
		t.Fatalf("unexpected launch spec: %v %s", err, payload)
	}
	response, payload = callAPI(t, http.MethodGet, server.URL+"/api/launch/nope", nil, false)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown launch should be 404, got %d %s", response.StatusCode, payload)
	}

	// Priority write without selected adapters must surface an error.
	response, payload = callAPI(t, http.MethodPost, server.URL+"/api/priority/apply", nil, true)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("apply priority without adapters should fail: %d %s", response.StatusCode, payload)
	}

	response, payload = callAPI(t, http.MethodPost, server.URL+"/api/server/stop", nil, true)
	if response.StatusCode != http.StatusOK || svc.Running() {
		t.Fatalf("stop failed: %d %s", response.StatusCode, payload)
	}
	// Launching while stopped is rejected.
	response, payload = callAPI(t, http.MethodPost, server.URL+"/api/launch/chrome", nil, true)
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(payload), "开启物理分流") {
		t.Fatalf("launch while stopped should be rejected: %d %s", response.StatusCode, payload)
	}
}

func TestAPIRejectsNonLoopbackRemote(t *testing.T) {
	svc, err := NewService(t.TempDir() + string([]byte{92}) + "config.json")
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	handler := NewAPI(svc, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	request.RemoteAddr = "192.168.1.50:5555"
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("non-loopback client must be rejected, got %d", recorder.Code)
	}
}
