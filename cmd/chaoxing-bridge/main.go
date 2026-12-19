// Command chaoxing-bridge 提供跨语言单二进制运行入口，支持：
//   - stdio：基于 stdin/stdout 的行分隔 JSON-RPC 2.0 子进程模式（适合 Python/Node.js/Electron/Tauri）
//   - serve：基于本机 HTTP 或 Unix Domain Socket 的 REST + SSE Sidecar 模式（适合多语言微服务）
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/bridge"
)

const maxBridgeRequestBytes = 20 << 20 // 20 MiB 单请求上限

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "stdio":
		return runStdioCommand(rest, stdin, stdout, stderr)
	case "serve":
		return runServeCommand(rest, stdout, stderr)
	case "version":
		raw, _ := json.MarshalIndent(map[string]any{
			"schema_version": bridge.SchemaVersion,
			"methods":        bridge.SupportedMethods(),
			"job_methods":    bridge.SupportedJobMethods(),
		}, "", "  ")
		_, _ = fmt.Fprintln(stdout, string(raw))
		return 0
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "未知子命令: %s\n", sub)
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "用法: chaoxing-bridge <stdio|serve|version> [选项]")
	_, _ = fmt.Fprintln(w, "  stdio   通过 stdin/stdout 运行 JSON-RPC 2.0（NDJSON）桥接服务")
	_, _ = fmt.Fprintln(w, "  serve   通过本地 HTTP 或 Unix Domain Socket 运行 REST + SSE Sidecar 服务")
	_, _ = fmt.Fprintln(w, "  version 输出当前桥接契约版本与支持的方法列表")
}

func loadConfigBytes(configPath, configJSON string) ([]byte, error) {
	if strings.TrimSpace(configJSON) != "" && strings.TrimSpace(configPath) != "" {
		return nil, errors.New("不能同时指定 --config 与 --config-json")
	}
	if strings.TrimSpace(configJSON) != "" {
		return []byte(configJSON), nil
	}
	if strings.TrimSpace(configPath) == "" {
		return nil, nil
	}
	return os.ReadFile(strings.TrimSpace(configPath))
}

func runStdioCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("stdio", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "引擎 JSON 配置文件路径")
	configJSON := fs.String("config-json", "", "内联引擎 JSON 配置")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfgBytes, err := loadConfigBytes(*configPath, *configJSON)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "读取配置失败: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, err := newStdioServer(cfgBytes, stdin, stdout, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "初始化桥接引擎失败: %v\n", err)
		return 1
	}
	defer srv.Close()

	if err := srv.Serve(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "stdio 服务异常退出: %v\n", err)
		return 1
	}
	return 0
}

func runServeCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listenAddr := fs.String("listen", "127.0.0.1:18765", "HTTP 监听地址（非回环地址必须配合 --token 使用）")
	unixPath := fs.String("unix", "", "Unix Domain Socket 监听路径（设置后优先使用 UDS 而非 TCP）")
	token := fs.String("token", os.Getenv("CHAOXING_BRIDGE_TOKEN"), "可选 Bearer 鉴权令牌（也可通过环境变量 CHAOXING_BRIDGE_TOKEN 传入）")
	configPath := fs.String("config", "", "引擎 JSON 配置文件路径")
	configJSON := fs.String("config-json", "", "内联引擎 JSON 配置")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfgBytes, err := loadConfigBytes(*configPath, *configJSON)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "读取配置失败: %v\n", err)
		return 1
	}

	if err := validateServeBind(*listenAddr, *unixPath, *token); err != nil {
		_, _ = fmt.Fprintf(stderr, "监听参数安全校验失败: %v\n", err)
		return 2
	}

	api, err := newHTTPBridgeServer(cfgBytes, *token)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "初始化 HTTP 桥接服务失败: %v\n", err)
		return 1
	}
	defer api.Close()

	var listener net.Listener
	if strings.TrimSpace(*unixPath) != "" {
		sockPath := strings.TrimSpace(*unixPath)
		listener, err = listenUnixSecure(sockPath)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "监听 Unix Socket 失败: %v\n", err)
			return 1
		}
		defer func() { _ = os.Remove(sockPath) }()
	} else {
		listener, err = net.Listen("tcp", strings.TrimSpace(*listenAddr))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "监听 TCP 失败: %v\n", err)
			return 1
		}
	}
	defer listener.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return serveHTTPWithContext(ctx, listener, api, stdout, stderr)
}

func listenUnixSecure(sockPath string) (net.Listener, error) {
	info, err := os.Lstat(sockPath)
	if err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("目标路径 %q 已存在且不是 Unix Socket，拒绝覆盖删除", sockPath)
		}
		if err := os.Remove(sockPath); err != nil {
			return nil, fmt.Errorf("清理旧 Unix Socket 失败: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("检查 Unix Socket 路径失败: %w", err)
	}
	return listenUnixWithPermissions(sockPath)
}

func serveHTTPWithContext(ctx context.Context, listener net.Listener, api *httpBridgeServer, stdout, stderr io.Writer) int {
	httpServer := &http.Server{
		Handler:           api.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	serveEnded := make(chan struct{})
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		select {
		case <-ctx.Done():
			// 先关闭所有桥接引擎与活跃 SSE 流，使在途请求与长连接立即解除阻塞，再优雅等待 HTTP 响应落盘。
			api.Close()
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpServer.Shutdown(shutdownCtx)
		case <-serveEnded:
			api.Close()
		}
	}()

	_, _ = fmt.Fprintf(stdout, "chaoxing-bridge listening on %s\n", listener.Addr().String())
	serveErr := httpServer.Serve(listener)
	close(serveEnded)
	<-shutdownDone
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		_, _ = fmt.Fprintf(stderr, "HTTP 服务退出异常: %v\n", serveErr)
		return 1
	}
	return 0
}

func decodeStrictJSONObject(raw []byte, target any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("请求内容必须是 JSON 对象")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("JSON 对象后包含多余数据")
		}
		return err
	}
	return nil
}

func validateServeBind(listenAddr, unixPath, token string) error {
	if strings.TrimSpace(unixPath) != "" {
		return nil
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(listenAddr))
	if err != nil {
		return fmt.Errorf("无效的 --listen 地址 %q: %w", listenAddr, err)
	}
	if isLoopbackBindHost(host) {
		return nil
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("监听非本机回环地址时必须通过 --token 或 CHAOXING_BRIDGE_TOKEN 配置访问令牌")
	}
	return nil
}

func isLoopbackBindHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
