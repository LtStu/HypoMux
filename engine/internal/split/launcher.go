package split

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ProxyEndpoint is the loopback endpoint of the split proxy as seen by the
// launched application. HTTPAddress is used because every Chromium-family
// browser and most command-line tools understand an HTTP proxy, and HTTPS is
// tunnelled through CONNECT.
type ProxyEndpoint struct {
	HTTPAddress  string
	SOCKSAddress string
}

// LaunchSpec is everything needed to start an application through the split
// proxy without touching global settings.
type LaunchSpec struct {
	AppID      string            `json:"app_id"`
	Name       string            `json:"name"`
	Path       string            `json:"path"`
	Args       []string          `json:"args"`
	Env        map[string]string `json:"env,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	Kind       AppKind           `json:"kind"`
	ProxyURL   string            `json:"proxy_url"`
	// Summary is a copy-friendly command line for troubleshooting.
	Summary string `json:"summary"`
}

const (
	// hostResolverRule sends every host name to the proxy. The browser cannot
	// resolve names through the campus DNS and fall back to the wired egress.
	hostResolverRule = "MAP * ~NOTFOUND , EXCLUDE localhost"
	defaultBypass    = "localhost,127.0.0.1,[::1]"
)

// ErrInvalidEndpoint is returned when the proxy endpoint is not loopback.
var ErrInvalidEndpoint = errors.New("本地代理端点必须是回环地址")

// ValidateEndpoint rejects non-loopback endpoints so a launch spec can never
// point an application at a remote or LAN proxy by accident.
func ValidateEndpoint(endpoint ProxyEndpoint) error {
	host, port, err := splitHostPort(endpoint.HTTPAddress)
	if err != nil {
		return ErrInvalidEndpoint
	}
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return ErrInvalidEndpoint
	}
	if port < 1 {
		return ErrInvalidEndpoint
	}
	return nil
}

// BuildLaunch compiles an application rule into a concrete launch spec.
// profileRoot is the directory under which isolated browser profiles are
// created; it is only used when the rule asks for profile isolation.
func BuildLaunch(rule AppRule, endpoint ProxyEndpoint, profileRoot string) (LaunchSpec, error) {
	if err := ValidateEndpoint(endpoint); err != nil {
		return LaunchSpec{}, err
	}
	normalized, err := rule.normalize(0)
	if err != nil {
		return LaunchSpec{}, err
	}
	proxyURL := "http://" + endpoint.HTTPAddress
	bypass := append([]string{"localhost", "127.0.0.1", "[::1]"}, normalized.Bypass...)
	bypassList := strings.Join(bypass, ";")
	noProxy := strings.Join(bypass, ",")

	spec := LaunchSpec{
		AppID:      normalized.ID,
		Name:       normalized.Name,
		Path:       normalized.Path,
		Kind:       normalized.Kind,
		ProxyURL:   proxyURL,
		WorkingDir: normalized.WorkingDir,
		Args:       []string{},
		Env:        map[string]string{},
	}

	switch normalized.Kind {
	case AppChromium:
		spec.Args = append(spec.Args, chromiumFlags(proxyURL, bypassList, normalized, profileRoot)...)
		spec.Args = append(spec.Args, normalized.Args...)
	case AppElectron:
		spec.Args = append(spec.Args, chromiumFlags(proxyURL, bypassList, normalized, profileRoot)...)
		spec.Args = append(spec.Args, normalized.Args...)
		mergeProxyEnv(spec.Env, proxyURL, noProxy)
	case AppEnv:
		mergeProxyEnv(spec.Env, proxyURL, noProxy)
		spec.Args = append(spec.Args, normalized.Args...)
	case AppCustom:
		spec.Args = append(spec.Args, normalized.Args...)
		if len(normalized.Env) > 0 {
			mergeProxyEnv(spec.Env, proxyURL, noProxy)
		}
	default:
		return LaunchSpec{}, fmt.Errorf("应用 %s 的类型 %q 无效", normalized.Name, normalized.Kind)
	}
	for key, value := range normalized.Env {
		spec.Env[key] = value
	}
	spec.Summary = formatCommand(spec.Path, spec.Args)
	return spec, nil
}

func chromiumFlags(proxyURL, bypassList string, rule AppRule, profileRoot string) []string {
	flags := []string{
		"--proxy-server=" + proxyURL,
		"--proxy-bypass-list=" + bypassList,
		"--host-resolver-rules=" + hostResolverRule,
		// HTTP/3 would leave the browser over UDP and bypass the proxy.
		"--disable-quic",
		// Keep Chromium's secure DNS from resolving names outside the proxy.
		"--disable-features=DnsOverHttps",
	}
	if rule.IsolateProfile && profileRoot != "" {
		flags = append(flags, "--user-data-dir="+filepath.Join(profileRoot, rule.ID))
	}
	return flags
}

func mergeProxyEnv(env map[string]string, proxyURL, noProxy string) {
	env["HTTP_PROXY"] = proxyURL
	env["HTTPS_PROXY"] = proxyURL
	env["ALL_PROXY"] = proxyURL
	env["http_proxy"] = proxyURL
	env["https_proxy"] = proxyURL
	env["all_proxy"] = proxyURL
	env["NO_PROXY"] = noProxy
	env["no_proxy"] = noProxy
}

func formatCommand(path string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, quoteIfNeeded(path))
	for _, arg := range args {
		parts = append(parts, quoteIfNeeded(arg))
	}
	return strings.Join(parts, " ")
}

func quoteIfNeeded(value string) string {
	if value == "" {
		return `""`
	}
	if strings.ContainsAny(value, " \t\"") {
		return `"` + strings.ReplaceAll(value, `"`, `\"`) + `"`
	}
	return value
}
