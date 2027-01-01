// Command hypomux-split is the dual-NIC physical split companion for HypoMux.
//
// It turns the manual chain from the community guide into one program:
//  1. 有线优先、热点次之的网卡跃点数与“尽量减少同时连接数”策略；
//  2. 仅监听回环地址的本地 SOCKS5/HTTP 代理，出站套接字绑定到热点网卡；
//  3. 按进程注入代理（Chromium 启动参数 / 环境变量），未列入名单的程序完全不受影响；
//  4. 断网保护（热点断开时名单内应用直接断网）、暂停开关与按网卡流量核对。
//
// It runs inside the HypoMux desktop Agent when used from the app, and can
// also be built as this standalone command. It never creates a TUN device or
// changes the Windows system proxy.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Hypostasis-Cat/HypoMux/desktop/internal/split"
)

//go:embed web
var webFiles embed.FS

func defaultConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "HypoMuxSplit", "config.json")
}

func main() {
	configPath := flag.String("config", defaultConfigPath(), "配置文件路径")
	webAddress := flag.String("web", "127.0.0.1:7788", "本地面板监听地址（必须是回环地址）")
	noWeb := flag.Bool("no-web", false, "不启动本地面板，仅运行分流代理")
	noStart := flag.Bool("no-start", false, "启动时不自动开启本地代理")
	openBrowser := flag.Bool("open", false, "启动后自动打开面板")
	check := flag.Bool("check", false, "打印网卡、优先级计划与代理状态后退出")
	asJSON := flag.Bool("json", false, "与 --check 一起使用，输出 JSON 状态")
	flag.Parse()

	svc, err := split.NewService(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "加载配置失败：", err)
		os.Exit(1)
	}

	if *check {
		status := svc.Status()
		if *asJSON {
			encoder := json.NewEncoder(os.Stdout)
			encoder.SetIndent("", "  ")
			_ = encoder.Encode(status)
			return
		}
		printCheck(svc, status)
		return
	}

	if !*noStart {
		if _, err := svc.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "警告：自动开启本地代理失败：", err)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *noWeb {
		fmt.Println("HypoMux 物理分流已启动（无面板模式），按 Ctrl+C 退出")
		<-ctx.Done()
		svc.Stop()
		return
	}

	if err := validateLoopback(*webAddress); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	sub, err := fs.Sub(webFiles, "web")
	if err != nil {
		fmt.Fprintln(os.Stderr, "内置面板资源缺失：", err)
		os.Exit(1)
	}
	handler := split.NewAPI(svc, staticHandler(sub))
	listener, err := net.Listen("tcp", *webAddress)
	if err != nil {
		fmt.Fprintln(os.Stderr, "面板端口监听失败：", err)
		os.Exit(1)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "面板服务异常：", err)
		}
	}()
	url := "http://" + listener.Addr().String() + "/"
	fmt.Println("HypoMux 物理分流面板：", url)
	fmt.Println("提示：按 Ctrl+C 退出面板并停止分流代理")
	if *openBrowser {
		openURL(url)
	}
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	svc.Stop()
}

func validateLoopback(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("面板监听地址格式错误，应为 127.0.0.1:端口")
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("面板只允许监听回环地址（127.0.0.1 或 [::1]）")
	}
	return nil
}

func staticHandler(sub fs.FS) http.Handler {
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; img-src 'self' data:")
		files.ServeHTTP(w, r)
	})
}

func openURL(url string) {
	// rundll32 avoids spawning a shell; failures are non-fatal.
	_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

func printCheck(svc *split.Service, status split.Status) {
	fmt.Printf("HypoMux 物理分流 v%s 自检\n", status.Version)
	fmt.Println("配置文件:", status.ConfigPath)
	fmt.Println("管理员权限:", yesNo(status.Elevated))
	fmt.Println()
	fmt.Println("== 网卡 ==")
	if len(status.Adapters) == 0 {
		fmt.Println("  （未发现可用网卡）")
	}
	for _, adapter := range status.Adapters {
		marker := "[ ]"
		switch adapter.ID {
		case status.Config.HotspotAdapter:
			marker = "[热点]"
		case status.Config.CampusAdapter:
			marker = "[有线]"
		}
		auto := "手动"
		if adapter.AutoMetric {
			auto = "自动"
		}
		state := "未连接"
		if adapter.Up {
			state = "已连接"
		}
		extra := adapter.Type
		if adapter.Virtual {
			extra += ",虚拟"
		}
		fmt.Printf("  %s %-22s %-14s %-8s 跃点数=%-5d(%s) IPv4=%-15s DNS=%s\n",
			marker, adapter.Name, extra, state, adapter.Metric, auto, orDash(adapter.IPv4), strings.Join(adapter.DNS, ","))
	}
	fmt.Println()
	fmt.Println("== 链路角色 ==")
	fmt.Printf("  热点出口: %s\n", describeRole(status.Hotspot))
	fmt.Printf("  有线出口: %s\n", describeRole(status.Campus))
	fmt.Printf("  上游方式: %s\n", status.UpstreamSummary)
	fmt.Println()
	fmt.Println("== 网卡优先级 ==")
	if status.PriorityPlanErr != "" {
		fmt.Println("  无法生成计划:", status.PriorityPlanErr)
	} else {
		fmt.Println(" ", split.DescribePlan(status.PriorityPlan))
	}
	if status.Backup != nil {
		fmt.Println("  已保存恢复记录:", status.Backup.AppliedAt.Format("2006-01-02 15:04:05"))
	}
	fmt.Println()
	fmt.Println("== 本地代理 ==")
	if status.Running {
		fmt.Printf("  运行中 SOCKS5=%s HTTP=%s 暂停=%s\n", status.Endpoints.SOCKS, status.Endpoints.HTTP, yesNo(status.Paused))
	} else {
		fmt.Println("  未启动")
	}
	fmt.Printf("  连接统计: 累计=%d 失败=%d 活动=%d 上行=%dB 下行=%dB\n",
		status.Stats.Total, status.Stats.Failed, status.Stats.Active, status.Stats.BytesUp, status.Stats.BytesDown)
	for _, warning := range status.Warnings {
		fmt.Println("  ! " + warning)
	}
}

func describeRole(role split.RoleAdapter) string {
	if role.Found && role.Adapter != nil {
		if role.Problem == "" {
			return fmt.Sprintf("%s (%s, %s)", role.Adapter.Name, role.Adapter.IPv4, role.Adapter.Type)
		}
		return fmt.Sprintf("%s —— %s", role.Adapter.Name, role.Problem)
	}
	return role.Problem
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func yesNo(value bool) string {
	if value {
		return "是"
	}
	return "否"
}
