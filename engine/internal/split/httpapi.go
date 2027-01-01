package split

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
)

// RequestHeader is required on state-changing requests. Browsers cannot add a
// custom header cross-origin without a CORS preflight, which this server never
// grants, so local dashboards of other origins cannot drive the API.
const RequestHeader = "X-Hypomux-Split"

// NewAPI builds the loopback HTTP API and optionally mounts a static dashboard
// handler at "/".
func NewAPI(svc *Service, dashboard http.Handler) http.Handler {
	api := &apiHandler{svc: svc}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", api.state)
	mux.HandleFunc("POST /api/config", api.saveConfig)
	mux.HandleFunc("POST /api/server/start", api.start)
	mux.HandleFunc("POST /api/server/stop", api.stop)
	mux.HandleFunc("POST /api/pause", api.pause)
	mux.HandleFunc("POST /api/priority/apply", api.applyPriority)
	mux.HandleFunc("POST /api/priority/restore", api.restorePriority)
	mux.HandleFunc("GET /api/launch/{id}", api.previewLaunch)
	mux.HandleFunc("POST /api/launch/{id}", api.launch)
	if dashboard != nil {
		mux.Handle("/", dashboard)
	}
	return localOnly(mux)
}

type apiHandler struct{ svc *Service }

func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			writeError(w, http.StatusForbidden, "只允许本机访问")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get(RequestHeader) != "1" {
			writeError(w, http.StatusForbidden, "缺少本地请求标记")
			return
		}
		if r.URL.Path != "/" && !strings.HasPrefix(r.URL.Path, "/api/") && strings.Contains(r.URL.Path, "..") {
			writeError(w, http.StatusBadRequest, "非法路径")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

type apiError struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, apiError{OK: false, Error: message})
}

type apiResult struct {
	OK      bool   `json:"ok"`
	Warning string `json:"warning,omitempty"`
	Status  *Status `json:"status,omitempty"`
}

func (a *apiHandler) respondStatus(w http.ResponseWriter, warning string) {
	status := a.svc.Status()
	writeJSON(w, http.StatusOK, apiResult{OK: true, Warning: warning, Status: &status})
}

func (a *apiHandler) state(w http.ResponseWriter, r *http.Request) {
	status := a.svc.Status()
	writeJSON(w, http.StatusOK, status)
}

func decodeBody(r *http.Request, target any) error {
	body := io.LimitReader(r.Body, 1<<20)
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return errors.New("请求体为空")
	}
	return json.Unmarshal(data, target)
}

func (a *apiHandler) saveConfig(w http.ResponseWriter, r *http.Request) {
	var cfg Config
	if err := decodeBody(r, &cfg); err != nil {
		writeError(w, http.StatusBadRequest, "配置格式错误："+err.Error())
		return
	}
	normalized, err := a.svc.ApplyConfig(cfg)
	if err != nil && normalized.Version == 0 {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	warning := ""
	if err != nil {
		warning = err.Error()
	}
	a.respondStatus(w, warning)
}

func (a *apiHandler) start(w http.ResponseWriter, r *http.Request) {
	if _, err := a.svc.Start(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.respondStatus(w, "")
}

func (a *apiHandler) stop(w http.ResponseWriter, r *http.Request) {
	a.svc.Stop()
	a.respondStatus(w, "")
}

func (a *apiHandler) pause(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Paused bool `json:"paused"`
	}
	if err := decodeBody(r, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if _, err := a.svc.SetPaused(payload.Paused); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.respondStatus(w, "")
}

func (a *apiHandler) applyPriority(w http.ResponseWriter, r *http.Request) {
	plan, backup, err := a.svc.ApplyPriority()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	status := a.svc.Status()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"plan":   plan,
		"backup": backup,
		"status": status,
	})
}

func (a *apiHandler) restorePriority(w http.ResponseWriter, r *http.Request) {
	if err := a.svc.RestorePriority(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.respondStatus(w, "")
}

func (a *apiHandler) previewLaunch(w http.ResponseWriter, r *http.Request) {
	spec, err := a.svc.BuildLaunch(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, spec)
}

func (a *apiHandler) launch(w http.ResponseWriter, r *http.Request) {
	spec, err := a.svc.LaunchApp(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "spec": spec})
}
