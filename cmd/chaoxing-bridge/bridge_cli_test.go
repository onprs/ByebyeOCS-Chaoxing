package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/bridge"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

func tlsServerCertPEM(server *httptest.Server) string {
	return string(pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: server.Certificate().Raw,
	}))
}

func newMockChaoxingServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/courses":
			io.WriteString(w, `<li class="course"><a href="/visit/stucoursemiddle?courseid=51&clazzid=61&cpi=71">进入</a><span class="course-name" title="桥接课"></span></li>`)
		case "/catalog":
			io.WriteString(w, `<div class="chapter_item" onclick="toOld('51','501','61')"><span class="catalog_name">桥接章</span></div>`)
		case "/cards":
			io.WriteString(w, `<script>mArg={"attachments":[{"type":"video","jobid":"jb51","objectId":"ob51","isPassed":false}]};</script>`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestStdioJSONRPCEndToEndAndNotifications(t *testing.T) {
	upstream := newMockChaoxingServer(t)
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)

	cfg, _ := json.Marshal(chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network: chaoxing.NetworkOptions{
			AllowedHosts:         []string{u.Hostname()},
			AllowPrivateNetworks: true,
			ExtraRootCAPEMs:      []string{tlsServerCertPEM(upstream)},
		},
		Pacing: chaoxing.PacingConfig{RequestIntervalMs: 50},
		Endpoints: chaoxing.Endpoints{
			CourseList: upstream.URL + "/courses",
			Catalog:    upstream.URL + "/catalog",
			Cards:      upstream.URL + "/cards",
		},
	})

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	srv, err := newStdioServer(cfg, inR, outW, io.Discard)
	if err != nil {
		t.Fatalf("newStdioServer 失败: %v", err)
	}
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(context.Background())
		_ = outW.Close()
	}()

	reader := bufio.NewScanner(outR)
	sendLine := func(v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inW.Write(append(raw, '\n')); err != nil {
			t.Fatal(err)
		}
	}

	// 1. 直接以 bridge 方法名调用 meta.info
	sendLine(map[string]any{"jsonrpc": "2.0", "id": "r1", "method": "meta.info"})
	if !reader.Scan() {
		t.Fatal("未收到 meta.info 响应")
	}
	var resp1 jsonRPCResponse
	if err := json.Unmarshal(reader.Bytes(), &resp1); err != nil || resp1.Error != nil {
		t.Fatalf("meta.info RPC 错误: %s / %v", reader.Text(), err)
	}
	meta, protoErr := bridge.UnmarshalEnvelope[map[string]any](resp1.Result)
	if protoErr != nil || meta["provider"] != chaoxing.ProviderName {
		t.Fatalf("meta.info 信封异常: %+v / %v", meta, protoErr)
	}

	// 2. 通过 course.list 经真实内置 TLS 客户端 + ExtraRootCAPEMs 请求本地测试服务
	sess := chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "u51", Domain: u.Hostname(), Path: "/"}},
		UserAgent:  chaoxing.DefaultUserAgent,
		Authorized: true,
	}
	sendLine(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "course.list", "params": map[string]any{"session": sess}})
	if !reader.Scan() {
		t.Fatal("未收到 course.list 响应")
	}
	var resp2 jsonRPCResponse
	if err := json.Unmarshal(reader.Bytes(), &resp2); err != nil || resp2.Error != nil {
		t.Fatalf("course.list RPC 错误: %s", reader.Text())
	}
	listRes, protoErr := bridge.UnmarshalEnvelope[chaoxing.CourseListResult](resp2.Result)
	if protoErr != nil || len(listRes.Courses) != 1 || listRes.Courses[0].Title != "桥接课" {
		t.Fatalf("course.list 结果异常: %+v / %v", listRes, protoErr)
	}

	// 3. 启动后台任务 bridge.job.start，验证响应与 bridge.event 实时通知流
	sendLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      "job-req",
		"method":  "bridge.job.start",
		"params": map[string]any{
			"method": "job.course.discover",
			"params": map[string]any{
				"session": sess,
				"course":  chaoxing.CourseRef{CourseID: "51", ClassID: "61", CPI: "71"},
			},
		},
	})

	sawStartResp := false
	sawCompletedNotify := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !(sawStartResp && sawCompletedNotify) {
		if !reader.Scan() {
			break
		}
		line := reader.Bytes()
		var generic map[string]json.RawMessage
		if json.Unmarshal(line, &generic) != nil {
			continue
		}
		if _, hasID := generic["id"]; hasID {
			var r jsonRPCResponse
			if json.Unmarshal(line, &r) == nil {
				started, err := bridge.UnmarshalEnvelope[bridge.JobStartResult](r.Result)
				if err == nil && started.JobID != "" {
					sawStartResp = true
				}
			}
		} else if _, hasMethod := generic["method"]; hasMethod {
			var note jsonRPCNotification
			if json.Unmarshal(line, &note) == nil && note.Method == "bridge.event" {
				var ev bridge.JobEvent
				if json.Unmarshal(note.Params, &ev) == nil && ev.Type == "completed" {
					sawCompletedNotify = true
				}
			}
		}
	}
	if !sawStartResp || !sawCompletedNotify {
		t.Fatalf("未收齐后台任务启动响应与完成通知: start=%v completed=%v", sawStartResp, sawCompletedNotify)
	}

	// 4. 创建与关闭独立引擎句柄
	sendLine(map[string]any{"jsonrpc": "2.0", "id": "mk", "method": "bridge.engine.create", "params": map[string]any{}})
	var createdHandle int64
	for reader.Scan() {
		var r jsonRPCResponse
		if json.Unmarshal(reader.Bytes(), &r) == nil && string(r.ID) == `"mk"` {
			d, err := bridge.UnmarshalEnvelope[struct {
				Handle int64 `json:"handle"`
			}](r.Result)
			if err != nil || d.Handle <= 0 {
				t.Fatalf("bridge.engine.create 失败: %+v / %v", d, err)
			}
			createdHandle = d.Handle
			break
		}
	}
	sendLine(map[string]any{"jsonrpc": "2.0", "id": "rm", "method": "bridge.engine.close", "params": map[string]any{"handle": createdHandle}})
	for reader.Scan() {
		var r jsonRPCResponse
		if json.Unmarshal(reader.Bytes(), &r) == nil && string(r.ID) == `"rm"` {
			break
		}
	}

	_ = inW.Close()
	if err := <-serveDone; err != nil {
		t.Fatalf("stdio Serve 退出错误: %v", err)
	}
}

func TestHTTPSidecarAuthInvokeAndSSEStream(t *testing.T) {
	if err := validateServeBind("0.0.0.0:18765", "", ""); err == nil {
		t.Fatal("非回环监听地址未配置 token 时应拒绝启动")
	}
	if err := validateServeBind("0.0.0.0:18765", "", "secret-token"); err != nil {
		t.Fatalf("配置 token 后应允许监听: %v", err)
	}
	if err := validateServeBind("127.0.0.1:18765", "", ""); err != nil {
		t.Fatalf("本机回环监听应允许无 token: %v", err)
	}

	upstream := newMockChaoxingServer(t)
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)

	cfg, _ := json.Marshal(chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network: chaoxing.NetworkOptions{
			AllowedHosts:         []string{u.Hostname()},
			AllowPrivateNetworks: true,
			ExtraRootCAPEMs:      []string{tlsServerCertPEM(upstream)},
		},
		Pacing: chaoxing.PacingConfig{RequestIntervalMs: 50},
		Endpoints: chaoxing.Endpoints{
			CourseList: upstream.URL + "/courses",
			Catalog:    upstream.URL + "/catalog",
			Cards:      upstream.URL + "/cards",
		},
	})

	api, err := newHTTPBridgeServer(cfg, "top-secret")
	if err != nil {
		t.Fatalf("newHTTPBridgeServer 失败: %v", err)
	}
	defer api.Close()

	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	// 1. /healthz 无需鉴权；/v1/meta 缺少 Bearer Token 返回 401。
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz 失败: %v", err)
	}
	_ = resp.Body.Close()

	resp, err = http.Get(ts.URL + "/v1/meta")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("未鉴权请求应返回 401，实际: %v / %d", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	doAuthReq := func(method, path string, body any) *http.Response {
		t.Helper()
		var r io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			r = bytes.NewReader(raw)
		}
		req, err := http.NewRequest(method, ts.URL+path, r)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer top-secret")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 2. /v1/invoke 调用 course.list
	sess := chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "u51", Domain: u.Hostname(), Path: "/"}},
		UserAgent:  chaoxing.DefaultUserAgent,
		Authorized: true,
	}
	invResp := doAuthReq(http.MethodPost, "/v1/invoke", map[string]any{
		"call_id": "http-1",
		"method":  "course.list",
		"params":  map[string]any{"session": sess},
	})
	invBody, _ := io.ReadAll(invResp.Body)
	_ = invResp.Body.Close()
	listRes, protoErr := bridge.UnmarshalEnvelope[chaoxing.CourseListResult](invBody)
	if protoErr != nil || len(listRes.Courses) != 1 || listRes.Courses[0].Title != "桥接课" {
		t.Fatalf("HTTP /v1/invoke 失败: %+v / %v", listRes, protoErr)
	}

	// 3. /v1/jobs 启动后台任务并通过 /v1/jobs/{id}/stream 消费 SSE 直到 completed。
	jobResp := doAuthReq(http.MethodPost, "/v1/jobs", map[string]any{
		"method": "job.course.discover",
		"params": map[string]any{
			"session": sess,
			"course":  chaoxing.CourseRef{CourseID: "51", ClassID: "61", CPI: "71"},
		},
	})
	jobBody, _ := io.ReadAll(jobResp.Body)
	_ = jobResp.Body.Close()
	started, protoErr := bridge.UnmarshalEnvelope[bridge.JobStartResult](jobBody)
	if protoErr != nil || started.JobID == "" {
		t.Fatalf("HTTP /v1/jobs 失败: %s / %v", string(jobBody), protoErr)
	}

	sseResp := doAuthReq(http.MethodGet, "/v1/jobs/"+started.JobID+"/stream?after_seq=0", nil)
	defer sseResp.Body.Close()
	if !strings.Contains(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE Content-Type 异常: %s", sseResp.Header.Get("Content-Type"))
	}
	sseBytes, err := io.ReadAll(sseResp.Body)
	if err != nil {
		t.Fatalf("读取 SSE 流失败: %v", err)
	}
	sseText := string(sseBytes)
	if !strings.Contains(sseText, "event: started") || !strings.Contains(sseText, "event: completed") {
		t.Fatalf("SSE 事件流不完整:\n%s", sseText)
	}
}

func TestBridgeBinarySubprocessSmoke(t *testing.T) {
	binName := "chaoxing-bridge"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	buildCmd := exec.Command("go", "build", "-tags", "secretfont_external", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("编译 chaoxing-bridge 失败: %v\n%s", err, string(out))
	}

	cmd := exec.Command(binPath, "stdio")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(stdin, `{"jsonrpc":"2.0","id":1,"method":"offline.encrypt_login","params":{"account":"13800138000","password":"secret"}}`+"\n")
	_ = stdin.Close()

	outBytes, err := io.ReadAll(stdout)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("子进程退出失败: %v", err)
	}
	var rpcResp jsonRPCResponse
	if err := json.Unmarshal(bytes.TrimSpace(outBytes), &rpcResp); err != nil || rpcResp.Error != nil {
		t.Fatalf("子进程 JSON-RPC 输出异常: %s", string(outBytes))
	}
	data, protoErr := bridge.UnmarshalEnvelope[map[string]any](rpcResp.Result)
	if protoErr != nil || data["fid"] != "-1" || data["uname"] == "13800138000" {
		t.Fatalf("子进程离线登录加密结果异常: %+v / %v", data, protoErr)
	}
}

func TestUnixListenSecureRejectsNonSocketAndSets0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix Socket 权限位与符号链接校验在 Unix 平台运行")
	}
	// 使用较短的临时目录路径，避免超出 Linux sun_path 108 字节上限。
	dir, err := os.MkdirTemp("", "cx-uds-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	// 1. 普通文件不得被删除覆盖。
	regularFile := filepath.Join(dir, "important.json")
	if err := os.WriteFile(regularFile, []byte(`{"keep":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if ln, err := listenUnixSecure(regularFile); err == nil {
		_ = ln.Close()
		t.Fatal("listenUnixSecure 应拒绝覆盖普通文件")
	}
	gotBytes, err := os.ReadFile(regularFile)
	if err != nil || string(gotBytes) != `{"keep":true}` {
		t.Fatalf("普通文件被破坏或删除: %v / %q", err, string(gotBytes))
	}

	// 2. 符号链接不得被删除覆盖。
	symlinkPath := filepath.Join(dir, "link.sock")
	if err := os.Symlink(regularFile, symlinkPath); err != nil {
		t.Fatal(err)
	}
	if ln, err := listenUnixSecure(symlinkPath); err == nil {
		_ = ln.Close()
		t.Fatal("listenUnixSecure 应拒绝覆盖符号链接")
	}
	if _, err := os.Lstat(symlinkPath); err != nil {
		t.Fatalf("符号链接被误删: %v", err)
	}

	// 3. 合法新路径应创建 0600 权限的 Socket，并允许替换残留旧 Socket。
	sockPath := filepath.Join(dir, "bridge.sock")
	ln, err := listenUnixSecure(sockPath)
	if err != nil {
		t.Fatalf("listenUnixSecure 首次监听失败: %v", err)
	}
	info, err := os.Lstat(sockPath)
	if err != nil {
		_ = ln.Close()
		t.Fatalf("读取 socket 元信息失败: %v", err)
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o600 {
		_ = ln.Close()
		t.Fatalf("socket 类型或权限不符合 0600: mode=%v", info.Mode())
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	_ = ln.Close()

	ln2, err := listenUnixSecure(sockPath)
	if err != nil {
		t.Fatalf("listenUnixSecure 替换残留旧 socket 失败: %v", err)
	}
	_ = ln2.Close()
}

func TestServeGracefulShutdownAbortsSSEAndWaitsInFlightInvoke(t *testing.T) {
	startedCourses := make(chan struct{})
	startedCatalog := make(chan struct{})
	testDone := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/courses":
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-startedCourses:
			default:
				close(startedCourses)
			}
			select {
			case <-r.Context().Done():
			case <-testDone:
			}
			return
		case "/catalog":
			select {
			case <-startedCatalog:
			default:
				close(startedCatalog)
			}
			select {
			case <-r.Context().Done():
			case <-testDone:
			}
			return
		default:
			http.NotFound(w, r)
		}
	}))
	defer func() {
		close(testDone)
		upstream.CloseClientConnections()
		upstream.Close()
	}()
	u, _ := url.Parse(upstream.URL)

	cfg, _ := json.Marshal(chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network: chaoxing.NetworkOptions{
			AllowedHosts:         []string{u.Hostname()},
			AllowPrivateNetworks: true,
			ExtraRootCAPEMs:      []string{tlsServerCertPEM(upstream)},
		},
		Pacing: chaoxing.PacingConfig{RequestIntervalMs: 50},
		Endpoints: chaoxing.Endpoints{
			CourseList: upstream.URL + "/courses",
			Catalog:    upstream.URL + "/catalog",
		},
	})
	api, err := newHTTPBridgeServer(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	exitCh := make(chan int, 1)
	go func() {
		exitCh <- serveHTTPWithContext(ctx, ln, api, io.Discard, io.Discard)
	}()

	baseURL := "http://" + ln.Addr().String()
	sess := chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "u1", Domain: u.Hostname(), Path: "/"}},
		UserAgent:  chaoxing.DefaultUserAgent,
		Authorized: true,
	}

	// 启动一个真正阻塞的后台任务并挂载长连 SSE。
	jobPayload, _ := json.Marshal(map[string]any{
		"method": "job.course.discover",
		"params": map[string]any{"session": sess, "course": chaoxing.CourseRef{CourseID: "1", ClassID: "2", CPI: "3"}},
	})
	jobResp, err := http.Post(baseURL+"/v1/jobs", "application/json", bytes.NewReader(jobPayload))
	if err != nil {
		t.Fatal(err)
	}
	jobBody, _ := io.ReadAll(jobResp.Body)
	_ = jobResp.Body.Close()
	startedJob, protoErr := bridge.UnmarshalEnvelope[bridge.JobStartResult](jobBody)
	if protoErr != nil {
		t.Fatalf("启动后台任务失败: %v", protoErr)
	}
	select {
	case <-startedCatalog:
	case <-time.After(3 * time.Second):
		t.Fatal("等待后台任务进入阻塞上游超时")
	}
	sseResp, err := http.Get(baseURL + "/v1/jobs/" + startedJob.JobID + "/stream?after_seq=0")
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()
	sseReadDone := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(sseResp.Body)
		sseReadDone <- err
	}()

	// 同时发起一个阻塞的 /v1/invoke，确认优雅退出时响应完整写回且不等待 5 秒超时。
	invDone := make(chan []byte, 1)
	go func() {
		body, _ := json.Marshal(map[string]any{
			"method": "course.list",
			"params": map[string]any{"session": sess},
		})
		resp, err := http.Post(baseURL+"/v1/invoke", "application/json", bytes.NewReader(body))
		if err != nil {
			invDone <- nil
			return
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		invDone <- raw
	}()

	select {
	case <-startedCourses:
	case <-time.After(3 * time.Second):
		t.Fatal("等待上游请求进入超时")
	}

	stopAt := time.Now()
	cancel()

	select {
	case code := <-exitCh:
		if code != 0 {
			t.Fatalf("serveHTTPWithContext 退出码非 0: %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("优雅关闭超时（疑似被 SSE 阻塞）")
	}
	if elapsed := time.Since(stopAt); elapsed > 2*time.Second {
		t.Fatalf("优雅关闭耗时过长（未及时中断 SSE/在途请求）: %v", elapsed)
	}
	select {
	case <-sseReadDone:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE 长连接未随优雅退出关闭")
	}
	invRaw := <-invDone
	if len(invRaw) == 0 || !json.Valid(invRaw) {
		t.Fatalf("在途 /v1/invoke 响应被截断或无效: %q", string(invRaw))
	}
}

func TestHTTPValidationAuthLimitsSSETruncatedLastEventIDAndCancel(t *testing.T) {
	upstreamCanceled := make(chan struct{}, 1)
	upstreamStarted := make(chan struct{}, 1)
	testDone := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case upstreamStarted <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				select {
				case upstreamCanceled <- struct{}{}:
				default:
				}
			case <-testDone:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer func() {
		close(testDone)
		upstream.CloseClientConnections()
		upstream.Close()
	}()
	u, _ := url.Parse(upstream.URL)

	cfg, _ := json.Marshal(chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network: chaoxing.NetworkOptions{
			AllowedHosts:         []string{u.Hostname()},
			AllowPrivateNetworks: true,
			ExtraRootCAPEMs:      []string{tlsServerCertPEM(upstream)},
		},
		Pacing:    chaoxing.PacingConfig{RequestIntervalMs: 50},
		Endpoints: chaoxing.Endpoints{CourseList: upstream.URL + "/slow"},
	})
	api, err := newHTTPBridgeServer(cfg, "SecretTok")
	if err != nil {
		t.Fatal(err)
	}
	api.maxBodyBytes = 1024
	defer api.Close()

	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	// 1. Bearer 鉴权大小写不敏感（P2-7）。
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/meta", nil)
	req.Header.Set("Authorization", "bearer SecretTok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("小写 bearer 鉴权应通过，实际: %v / %d", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 2. 请求体超限返回 413（P2-7）。
	bigBody := strings.Repeat("a", 2048)
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/invoke", strings.NewReader(bigBody))
	req.Header.Set("Authorization", "BEARER SecretTok")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限请求体应返回 413，实际: %v / %d", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 3. 严格未知字段校验与非法 handle / 查询参数返回 400（P1-6）。
	badCases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/v1/invoke", `{"method":"meta.info","handleId":2}`},
		{http.MethodPost, "/v1/invoke", `{"method":"meta.info","handle":-1}`},
		{http.MethodPost, "/v1/cancel", `{"id":"c1","unknown":1}`},
		{http.MethodPost, "/v1/jobs", `{"method":"job.course.discover","extra":true}`},
		{http.MethodGet, "/v1/jobs/job-1/events?handle=abc", ""},
		{http.MethodGet, "/v1/jobs/job-1/events?after_seq=-1", ""},
		{http.MethodGet, "/v1/jobs/job-1/events?wait_ms=bad", ""},
		{http.MethodGet, "/v1/jobs/job-1/stream?handle=-2", ""},
		{http.MethodDelete, "/v1/engines/" + strconv.FormatInt(api.defaultHandle, 10), ""},
	}
	for _, tc := range badCases {
		var r io.Reader
		if tc.body != "" {
			r = strings.NewReader(tc.body)
		}
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, r)
		req.Header.Set("Authorization", "Bearer SecretTok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s %s 应返回 400，实际 %d: %s", tc.method, tc.path, resp.StatusCode, string(raw))
		}
		_, protoErr := bridge.UnmarshalEnvelope[any](raw)
		if protoErr == nil || protoErr.Code != protocol.CodeBridgeInvalidRequest {
			t.Fatalf("%s %s 应返回 CodeBridgeInvalidRequest，实际: %v", tc.method, tc.path, protoErr)
		}
	}

	// 4. 客户端断开 /v1/invoke 时应取消底层上游请求（P2-3）。
	sess := chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "u1", Domain: u.Hostname(), Path: "/"}},
		UserAgent:  chaoxing.DefaultUserAgent,
		Authorized: true,
	}
	invBody, _ := json.Marshal(map[string]any{"method": "course.list", "params": map[string]any{"session": sess}})
	reqCtx, reqCancel := context.WithCancel(context.Background())
	invReq, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, ts.URL+"/v1/invoke", bytes.NewReader(invBody))
	invReq.Header.Set("Authorization", "Bearer SecretTok")
	go func() {
		r, err := http.DefaultClient.Do(invReq)
		if err == nil {
			_ = r.Body.Close()
		}
	}()
	select {
	case <-upstreamStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("未观察到上游请求启动")
	}
	reqCancel()
	select {
	case <-upstreamCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("客户端断开 /v1/invoke 后底层上游请求未被取消")
	}

	// 5. SSE 未知任务返回 404（P3-5）、截断信号推送 event: truncated（P1-5）与 Last-Event-ID 续传（P2-3）。
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/v1/jobs/no-such-job/stream", nil)
	req.Header.Set("Authorization", "Bearer SecretTok")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("SSE 未知任务应返回 404，实际: %v / %d", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	var observedAfterSeq int64 = -1
	origPoll := api.pollEventsFn
	api.pollEventsFn = func(ctx context.Context, handle int64, jobID string, afterSeq, waitMs int64) []byte {
		if jobID == "job-trunc-sse" {
			observedAfterSeq = afterSeq
			return bridge.MarshalOK(bridge.JobPollResult{
				JobID:     jobID,
				Method:    "job.media.run",
				Done:      true,
				Status:    "completed",
				OldestSeq: 16,
				LastSeq:   17,
				Truncated: true,
				Events: []bridge.JobEvent{
					{Seq: 16, JobID: jobID, Method: "job.media.run", Type: "observation"},
					{Seq: 17, JobID: jobID, Method: "job.media.run", Type: "completed"},
				},
			})
		}
		return origPoll(ctx, handle, jobID, afterSeq, waitMs)
	}
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/v1/jobs/job-trunc-sse/stream", nil)
	req.Header.Set("Authorization", "Bearer SecretTok")
	req.Header.Set("Last-Event-ID", "5")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sseRaw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	sseStr := string(sseRaw)
	if observedAfterSeq != 5 {
		t.Fatalf("SSE 未采用 Last-Event-ID=5，实际 afterSeq=%d", observedAfterSeq)
	}
	truncIdx := strings.Index(sseStr, "event: truncated\n")
	obsIdx := strings.Index(sseStr, "event: observation\n")
	if truncIdx < 0 || obsIdx < 0 || truncIdx >= obsIdx || !strings.Contains(sseStr, `"oldest_seq":16`) {
		t.Fatalf("SSE 未在事件前输出 truncated 信号:\n%s", sseStr)
	}
}

func TestStdioJSONRPCComplianceOversizeLineDefaultHandleAndMultiEngineEvents(t *testing.T) {
	upstream := newMockChaoxingServer(t)
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)

	cfg, _ := json.Marshal(chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network: chaoxing.NetworkOptions{
			AllowedHosts:         []string{u.Hostname()},
			AllowPrivateNetworks: true,
			ExtraRootCAPEMs:      []string{tlsServerCertPEM(upstream)},
		},
		Pacing: chaoxing.PacingConfig{RequestIntervalMs: 50},
		Endpoints: chaoxing.Endpoints{
			CourseList: upstream.URL + "/courses",
			Catalog:    upstream.URL + "/catalog",
			Cards:      upstream.URL + "/cards",
		},
	})

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	srv, err := newStdioServer(cfg, inR, outW, io.Discard)
	if err != nil {
		t.Fatal(err)
	}

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(context.Background())
		_ = outW.Close()
	}()
	reader := bufio.NewScanner(outR)

	readResp := func() jsonRPCResponse {
		t.Helper()
		if !reader.Scan() {
			t.Fatal("未读取到 JSON-RPC 响应行")
		}
		var r jsonRPCResponse
		if err := json.Unmarshal(reader.Bytes(), &r); err != nil {
			t.Fatalf("解析响应失败: %v / %s", err, reader.Text())
		}
		return r
	}

	// 1. JSON-RPC 2.0 规范边界（P1-7）：非对象、缺 method 无 id、版本非 2.0、非法 id、未知字段。
	invalidLines := []struct {
		line     string
		wantCode int
		wantID   string
	}{
		{`{bad json`, -32700, `null`},
		{`null`, -32600, `null`},
		{`[]`, -32600, `null`},
		{`{"jsonrpc":"2.0"}`, -32600, `null`},
		{`{"jsonrpc":"1.0","id":1,"method":"meta.info"}`, -32600, `1`},
		{`{"jsonrpc":"2.0","id":true,"method":"meta.info"}`, -32600, `null`},
		{`{"jsonrpc":"2.0","id":[1],"method":"meta.info"}`, -32600, `null`},
		{`{"jsonrpc":"2.0","id":"x","method":"meta.info","extra":1}`, -32600, `"x"`},
	}
	for _, tc := range invalidLines {
		_, _ = io.WriteString(inW, tc.line+"\n")
		r := readResp()
		if r.Error == nil || r.Error.Code != tc.wantCode || string(r.ID) != tc.wantID {
			t.Fatalf("输入 %s 预期 code=%d id=%s，实际 err=%+v id=%s", tc.line, tc.wantCode, tc.wantID, r.Error, string(r.ID))
		}
	}

	// 2. 禁止关闭默认句柄 + bridge.* 严格未知字段与负数 handle 校验（P1-6）。
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":"close-def","method":"bridge.engine.close","params":{"handle":`+strconv.FormatInt(srv.defaultHandle, 10)+`}}`+"\n")
	closeDefResp := readResp()
	if _, pErr := bridge.UnmarshalEnvelope[any](closeDefResp.Result); pErr == nil || pErr.Code != protocol.CodeBridgeInvalidRequest {
		t.Fatalf("关闭默认句柄应被拒绝: %v", pErr)
	}
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":"unk","method":"bridge.invoke","params":{"method":"meta.info","handleId":2}}`+"\n")
	unkResp := readResp()
	if _, pErr := bridge.UnmarshalEnvelope[any](unkResp.Result); pErr == nil || pErr.Code != protocol.CodeBridgeInvalidRequest {
		t.Fatalf("bridge.invoke 未知字段应被拒绝: %v", pErr)
	}
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":"neg","method":"bridge.invoke","params":{"method":"meta.info","handle":-1}}`+"\n")
	negResp := readResp()
	if _, pErr := bridge.UnmarshalEnvelope[any](negResp.Result); pErr == nil || pErr.Code != protocol.CodeBridgeInvalidRequest {
		t.Fatalf("bridge.invoke 负数 handle 应被拒绝: %v", pErr)
	}

	// 3. 多引擎并发后台任务推送 bridge.event 时必须携带来源 handle（P2-2）。
	createReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "mk2",
		"method":  "bridge.engine.create",
		"params":  json.RawMessage(cfg),
	})
	_, _ = inW.Write(append(createReq, '\n'))
	mkResp := readResp()
	mkData, pErr := bridge.UnmarshalEnvelope[struct {
		Handle int64 `json:"handle"`
	}](mkResp.Result)
	if pErr != nil || mkData.Handle <= 0 || mkData.Handle == srv.defaultHandle {
		t.Fatalf("创建第二引擎失败: %+v / %v", mkData, pErr)
	}

	sess := chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "u51", Domain: u.Hostname(), Path: "/"}},
		UserAgent:  chaoxing.DefaultUserAgent,
		Authorized: true,
	}
	job2Req, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "j2",
		"method":  "bridge.job.start",
		"params": map[string]any{
			"handle": mkData.Handle,
			"method": "job.course.discover",
			"params": map[string]any{
				"session": sess,
				"course":  chaoxing.CourseRef{CourseID: "51", ClassID: "61", CPI: "71"},
			},
		},
	})
	_, _ = inW.Write(append(job2Req, '\n'))

	sawCompletedWithHandle := false
	for reader.Scan() {
		var note jsonRPCNotification
		if json.Unmarshal(reader.Bytes(), &note) == nil && note.Method == "bridge.event" {
			var ev struct {
				Handle int64  `json:"handle"`
				Type   string `json:"type"`
			}
			if json.Unmarshal(note.Params, &ev) == nil && ev.Handle == mkData.Handle && ev.Type == "completed" {
				sawCompletedWithHandle = true
				break
			}
		}
	}
	if !sawCompletedWithHandle {
		t.Fatalf("未收到携带 handle=%d 的 bridge.event 完成通知", mkData.Handle)
	}

	_ = inW.Close()
	if err := <-serveDone; err != nil {
		t.Fatalf("stdio Serve 异常退出: %v", err)
	}

	// 4. 独立验证超长行回传 -32600 且进程不退出，后续请求仍可正常执行（P1-7）。
	inR2, inW2 := io.Pipe()
	outR2, outW2 := io.Pipe()
	srv2, err := newStdioServer(nil, inR2, outW2, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	srv2.maxLineBytes = 256
	done2 := make(chan error, 1)
	go func() {
		done2 <- srv2.Serve(context.Background())
		_ = outW2.Close()
	}()
	sc2 := bufio.NewScanner(outR2)
	_, _ = io.WriteString(inW2, strings.Repeat("Z", 600)+"\n")
	if !sc2.Scan() {
		t.Fatal("未收到超长行错误帧")
	}
	var overResp jsonRPCResponse
	if err := json.Unmarshal(sc2.Bytes(), &overResp); err != nil || overResp.Error == nil || overResp.Error.Code != -32600 || string(overResp.ID) != "null" {
		t.Fatalf("超长行响应异常: %s", sc2.Text())
	}
	_, _ = io.WriteString(inW2, `{"jsonrpc":"2.0","id":"after-over","method":"meta.info"}`+"\n")
	if !sc2.Scan() {
		t.Fatal("超长行之后服务提前终止")
	}
	var okResp jsonRPCResponse
	if err := json.Unmarshal(sc2.Bytes(), &okResp); err != nil || okResp.Error != nil || string(okResp.ID) != `"after-over"` {
		t.Fatalf("超长行之后后续请求应正常执行: %s", sc2.Text())
	}
	_ = inW2.Close()
	if err := <-done2; err != nil {
		t.Fatalf("srv2 Serve 退出异常: %v", err)
	}
}

func TestHTTPAndStdioConcurrentCreateAndCloseNoLeak(t *testing.T) {
	api, err := newHTTPBridgeServer(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Post(ts.URL+"/v1/engines", "application/json", strings.NewReader(`{}`))
			if err == nil {
				_, _ = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}
		}()
	}
	api.Close()
	wg.Wait()

	api.mu.Lock()
	remaining := len(api.handles)
	api.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("HTTP Close 后残留未关闭句柄: %d", remaining)
	}

	inR, inW := io.Pipe()
	srv, err := newStdioServer(nil, inR, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx)
	}()
	for i := range 6 {
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":`+strconv.Itoa(i)+`,"method":"bridge.engine.create","params":{}}`+"\n")
	}
	cancel()
	_ = inW.Close()
	<-serveDone

	srv.mu.Lock()
	remainingStdio := len(srv.handles)
	srv.mu.Unlock()
	if remainingStdio != 0 {
		t.Fatalf("stdio Close 后残留未关闭句柄: %d", remainingStdio)
	}
}

func TestOpenAPISpecCoversAllHTTPRoutes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "schema", "openapi-v1.yaml"))
	if err != nil {
		t.Fatalf("读取 schema/openapi-v1.yaml 失败: %v", err)
	}
	text := string(raw)
	if !strings.HasPrefix(text, "openapi: 3.1.0\n") {
		t.Fatalf("openapi-v1.yaml 缺少 openapi: 3.1.0 版本声明")
	}
	requiredRoutes := []string{
		"  /healthz:\n    get:",
		"  /v1/meta:\n    get:",
		"  /v1/engines:\n    post:",
		"  /v1/engines/{handle}:\n    delete:",
		"  /v1/invoke:\n    post:",
		"  /v1/cancel:\n    post:",
		"  /v1/jobs:\n    post:",
		"  /v1/jobs/{jobID}/events:\n    get:",
		"  /v1/jobs/{jobID}/stream:\n    get:",
	}
	for _, route := range requiredRoutes {
		if !strings.Contains(text, route) {
			t.Fatalf("schema/openapi-v1.yaml 缺少路由契约声明:\n%s", route)
		}
	}
	for _, marker := range []string{"BearerAuth", "Last-Event-ID", "text/event-stream", "event: truncated"} {
		if !strings.Contains(text, marker) {
			t.Fatalf("schema/openapi-v1.yaml 缺少关键契约说明 %q", marker)
		}
	}
}
