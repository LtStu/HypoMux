package agent

import (
	"encoding/json"
	"net"
	"path/filepath"
	"testing"

	"github.com/Hypostasis-Cat/HypoMux/desktop/internal/control"
	"github.com/Hypostasis-Cat/HypoMux/desktop/internal/split"
)

// freeSplitPorts reserves two distinct loopback TCP ports, then releases them
// for the service to bind.
func freeSplitPorts(t *testing.T) (int, int) {
	t.Helper()
	first, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	port := func(l net.Listener) int { return l.Addr().(*net.TCPAddr).Port }
	a, b := port(first), port(second)
	if a == b {
		t.Fatal("duplicate ephemeral port")
	}
	return a, b
}

var splitMethods = []string{
	"split.state", "split.config.save", "split.server.start", "split.server.stop",
	"split.pause", "split.priority.apply", "split.priority.restore", "split.launch",
}

func decodeSplitReply(t *testing.T, out control.Response) splitReply {
	t.Helper()
	if out.Error != nil {
		t.Fatalf("unexpected control error: %+v", out.Error)
	}
	var reply splitReply
	if err := json.Unmarshal(out.Result, &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

func TestSplitDesktopOnly(t *testing.T) {
	a := testAgent(t, nil)
	for _, method := range splitMethods {
		r := reqFor(a, method)
		for _, role := range []control.Role{"", control.CLI, control.MCP, control.Launcher} {
			if out := ask(a, role, r); out.Error == nil || out.Error.Code != "forbidden" {
				t.Fatalf("%s allowed %s", method, role)
			}
		}
		if out := a.Handle(t.Context(), control.Peer{Role: control.Desktop}, r); out.Error == nil || out.Error.Code != "forbidden" {
			t.Fatal("missing peer identity", method)
		}
		r.AgentID = ""
		if out := ask(a, control.Desktop, r); out.Error == nil || out.Error.Code != "stale" {
			t.Fatal("unbound client accepted", method)
		}
	}
}

func TestSplitConfigurationLivesWithAgentData(t *testing.T) {
	a := testAgent(t, nil)
	reply := decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.state")))
	if reply.Status == nil || reply.Error != "" {
		t.Fatalf("state unavailable: %+v", reply)
	}
	want := filepath.Join(filepath.Dir(a.Settings.ConfigPath()), "split", "config.json")
	if reply.Status.ConfigPath != want {
		t.Fatalf("unexpected config path %q, want %q", reply.Status.ConfigPath, want)
	}
	if reply.Status.Config.ListenHost != "127.0.0.1" {
		t.Fatalf("defaults not loaded: %+v", reply.Status.Config)
	}
}

func TestSplitRejectsInvalidConfigurationAndKeepsPreviousOne(t *testing.T) {
	a := testAgent(t, nil)
	invalid := split.Defaults()
	invalid.ListenHost = "0.0.0.0"
	raw, _ := json.Marshal(invalid)
	reply := decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.config.save", json.RawMessage(raw))))
	if reply.Error == "" {
		t.Fatal("non-loopback listen host accepted")
	}
	if reply.Status == nil || reply.Status.Config.ListenHost != "127.0.0.1" {
		t.Fatalf("previous configuration was not preserved: %+v", reply.Status)
	}

	valid := split.Defaults()
	valid.HotspotAdapter = "wifi-id"
	valid.CampusAdapter = "eth-id"
	valid.SOCKSPort, valid.HTTPPort = freeSplitPorts(t)
	raw, _ = json.Marshal(valid)
	reply = decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.config.save", json.RawMessage(raw))))
	if reply.Error != "" || reply.Status == nil {
		t.Fatalf("valid configuration rejected: %+v", reply)
	}
	if reply.Status.Config.HotspotAdapter != "wifi-id" || reply.Status.Config.CampusAdapter != "eth-id" {
		t.Fatalf("configuration not applied: %+v", reply.Status.Config)
	}
	if _, err := split.LoadConfig(reply.Status.ConfigPath); err != nil {
		t.Fatal("configuration was not persisted", err)
	}
}

func TestSplitProxyLifecycleAndPause(t *testing.T) {
	a := testAgent(t, nil)
	cfg := split.Defaults()
	cfg.SOCKSPort, cfg.HTTPPort = freeSplitPorts(t)
	raw, _ := json.Marshal(cfg)
	if reply := decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.config.save", json.RawMessage(raw)))); reply.Error != "" {
		t.Fatalf("save failed: %s", reply.Error)
	}

	reply := decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.server.start")))
	if reply.Error != "" || reply.Status == nil || !reply.Status.Running {
		t.Fatalf("proxy did not start: %+v", reply)
	}
	if reply.Status.Endpoints.HTTP == "" || reply.Status.Endpoints.SOCKS == "" {
		t.Fatalf("missing endpoints: %+v", reply.Status.Endpoints)
	}

	reply = decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.pause", true)))
	if reply.Error != "" || reply.Status == nil || !reply.Status.Paused {
		t.Fatalf("pause failed: %+v", reply)
	}
	reply = decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.pause", false)))
	if reply.Error != "" || reply.Status == nil || reply.Status.Paused {
		t.Fatalf("resume failed: %+v", reply)
	}

	reply = decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.server.stop")))
	if reply.Error != "" || reply.Status == nil || reply.Status.Running {
		t.Fatalf("proxy did not stop: %+v", reply)
	}
	// Stop is idempotent and leaves the configuration intact.
	reply = decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.server.stop")))
	if reply.Error != "" || reply.Status == nil || reply.Status.Config.SOCKSPort != cfg.SOCKSPort {
		t.Fatalf("stop mutated state: %+v", reply)
	}
}

func TestSplitLaunchRequiresRunningProxy(t *testing.T) {
	a := testAgent(t, nil)
	cfg := split.Defaults()
	cfg.SOCKSPort, cfg.HTTPPort = freeSplitPorts(t)
	cfg.Apps = []split.AppRule{{ID: "browser", Name: "Browser", Path: `C:\Windows\System32\cmd.exe`, Kind: split.AppChromium}}
	raw, _ := json.Marshal(cfg)
	if reply := decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.config.save", json.RawMessage(raw)))); reply.Error != "" {
		t.Fatalf("save failed: %s", reply.Error)
	}
	reply := decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.launch", "browser")))
	if reply.Error == "" || reply.Status == nil || reply.Status.Running {
		t.Fatalf("launch before start must fail: %+v", reply)
	}
	reply = decodeSplitReply(t, ask(a, control.Desktop, reqFor(a, "split.launch", "missing")))
	if reply.Error == "" {
		t.Fatal("unknown application id accepted")
	}
}
