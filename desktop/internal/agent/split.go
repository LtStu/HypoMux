package agent

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/Hypostasis-Cat/HypoMux/desktop/internal/control"
	"github.com/Hypostasis-Cat/HypoMux/desktop/internal/split"
)

// splitReply keeps user-facing failures in-band so the UI can show the
// original message (validation, missing adapter, missing privilege) together
// with the latest snapshot. Only transport or identity problems are errors.
type splitReply struct {
	Status *split.Status     `json:"status,omitempty"`
	Launch *split.LaunchSpec `json:"launch,omitempty"`
	Error  string            `json:"error,omitempty"`
}

// registerSplit hosts the dual-NIC physical split service inside the Agent.
// State lives beside the application configuration so the same background
// process that reads adapters and owns the session also owns this proxy.
func (a *Agent) registerSplit() {
	path := filepath.Join(filepath.Dir(a.Settings.ConfigPath()), "split", "config.json")
	a.splitSvc, a.splitErr = split.NewService(path)
	guard := func(fn call) call {
		return func(ctx context.Context, p control.Peer, r control.Request) (any, error) {
			if p.PID == 0 {
				return nil, control.Failure("forbidden", "未识别桌面进程")
			}
			if r.AgentID != a.router.id {
				return nil, control.Failure("stale", "请先核对后台身份")
			}
			return fn(ctx, p, r)
		}
	}
	on := a.router.register
	on("split.state", guard(get(a.splitState)), control.Desktop)
	on("split.config.save", guard(one(func(cfg split.Config) (splitReply, error) { return a.splitSave(cfg), nil })), control.Desktop)
	on("split.server.start", guard(get(func() splitReply {
		return a.splitAction(func(s *split.Service) error {
			_, err := s.Start()
			return err
		})
	})), control.Desktop)
	on("split.server.stop", guard(get(func() splitReply {
		return a.splitAction(func(s *split.Service) error {
			s.Stop()
			return nil
		})
	})), control.Desktop)
	on("split.pause", guard(one(func(paused bool) (splitReply, error) {
		return a.splitAction(func(s *split.Service) error {
			_, err := s.SetPaused(paused)
			return err
		}), nil
	})), control.Desktop)
	on("split.priority.apply", guard(get(func() splitReply {
		return a.splitAction(func(s *split.Service) error {
			_, _, err := s.ApplyPriority()
			return err
		})
	})), control.Desktop)
	on("split.priority.restore", guard(get(func() splitReply {
		return a.splitAction(func(s *split.Service) error { return s.RestorePriority() })
	})), control.Desktop)
	on("split.launch", guard(one(func(appID string) (splitReply, error) { return a.splitLaunch(appID), nil })), control.Desktop)
}

func (a *Agent) splitService() (*split.Service, error) {
	if a.splitErr != nil {
		return nil, a.splitErr
	}
	if a.splitSvc == nil {
		return nil, errors.New("物理分流服务未初始化")
	}
	return a.splitSvc, nil
}

func (a *Agent) splitState() splitReply {
	svc, err := a.splitService()
	if err != nil {
		return splitReply{Error: err.Error()}
	}
	status := svc.Status()
	return splitReply{Status: &status}
}

// splitAction runs one operation and always returns the latest snapshot so a
// partial success (for example a saved config whose new port failed to bind)
// is visible to the UI together with the error.
func (a *Agent) splitAction(run func(*split.Service) error) splitReply {
	svc, err := a.splitService()
	if err != nil {
		return splitReply{Error: err.Error()}
	}
	failure := run(svc)
	status := svc.Status()
	reply := splitReply{Status: &status}
	if failure != nil {
		reply.Error = failure.Error()
	}
	return reply
}

func (a *Agent) splitSave(cfg split.Config) splitReply {
	return a.splitAction(func(s *split.Service) error {
		_, err := s.ApplyConfig(cfg)
		return err
	})
}

func (a *Agent) splitLaunch(appID string) splitReply {
	svc, err := a.splitService()
	if err != nil {
		return splitReply{Error: err.Error()}
	}
	spec, launchErr := svc.LaunchApp(appID)
	status := svc.Status()
	reply := splitReply{Status: &status}
	if launchErr != nil {
		reply.Error = launchErr.Error()
		return reply
	}
	reply.Launch = &spec
	return reply
}
