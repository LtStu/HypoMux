package split

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// LaunchApp starts a configured application with the proxy settings injected
// into its command line and environment. The parent environment is kept, with
// the proxy variables overriding any inherited ones.
func (s *Service) LaunchApp(appID string) (LaunchSpec, error) {
	s.mu.Lock()
	running := s.srv != nil && s.srv.Running()
	s.mu.Unlock()
	if !running {
		return LaunchSpec{}, errors.New("请先开启物理分流，再启动名单内的应用")
	}
	spec, err := s.BuildLaunch(appID)
	if err != nil {
		return LaunchSpec{}, err
	}
	command := exec.Command(spec.Path, spec.Args...)
	if spec.WorkingDir != "" {
		command.Dir = spec.WorkingDir
	}
	command.Env = mergeEnv(os.Environ(), spec.Env)
	command.SysProcAttr = detachedProcAttr()
	if err := command.Start(); err != nil {
		return spec, fmt.Errorf("启动 %s 失败：%w", spec.Name, err)
	}
	go func() { _ = command.Wait() }()
	return spec, nil
}

// mergeEnv overlays values onto a KEY=VALUE environment list.
func mergeEnv(base []string, overlay map[string]string) []string {
	if len(overlay) == 0 {
		return base
	}
	result := make([]string, 0, len(base)+len(overlay))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := overlay[strings.ToUpper(key)]; replaced {
			continue
		}
		if _, replaced := overlay[key]; replaced {
			continue
		}
		result = append(result, entry)
	}
	for key, value := range overlay {
		result = append(result, key+"="+value)
	}
	return result
}
