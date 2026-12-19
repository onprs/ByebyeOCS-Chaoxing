//go:build cgo

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestCABISharedLibraryBuildAndCrossLanguageInvocation 真实编译 -buildmode=c-shared 动态库与 C 头文件，
// 并使用真实 C 编译器链接测试头文件可用性及 Python ctypes 执行含函数指针回调的端到端跨语言调用。
func TestCABISharedLibraryBuildAndCrossLanguageInvocation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("动态库 .so + gcc/ctypes 验证在 Unix 平台执行")
	}

	tmpDir := t.TempDir()
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	libPath := filepath.Join(tmpDir, "libchaoxing"+ext)
	headerPath := filepath.Join(tmpDir, "libchaoxing.h")

	buildCmd := exec.Command("go", "build", "-buildmode=c-shared", "-tags", "secretfont_external", "-o", libPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("编译 c-shared 动态库失败: %v\n%s", err, string(out))
	}
	headerBytes, err := os.ReadFile(headerPath)
	if err != nil {
		t.Fatalf("未生成 C 头文件 %s: %v", headerPath, err)
	}
	headerText := string(headerBytes)
	for _, symbol := range []string{
		"chaoxing_version",
		"chaoxing_create_engine",
		"chaoxing_create_engine_with_hooks",
		"chaoxing_create_engine_ex",
		"chaoxing_invoke",
		"chaoxing_cancel",
		"chaoxing_start_job",
		"chaoxing_poll_events",
		"chaoxing_set_event_sink",
		"chaoxing_close_engine",
		"chaoxing_secretfont_status",
		"chaoxing_load_secretfont_ref_file",
		"chaoxing_load_secretfont_ref_bytes",
		"chaoxing_release_secretfont_ref",
		"chaoxing_free_string",
	} {
		if !strings.Contains(headerText, symbol) {
			t.Fatalf("生成的 C 头文件缺少导出符号 %s", symbol)
		}
	}

	for _, forbidden := range []string{
		"static inline",
		"cabi_call_",
		"chaoxing_call_",
	} {
		if strings.Contains(headerText, forbidden) {
			t.Fatalf("生成的公开 C 头文件不应泄漏内部实现符号 %q", forbidden)
		}
	}
	if !strings.Contains(headerText, "chaoxing_cstr*") {
		t.Fatalf("生成的公开 C 头文件应通过 chaoxing_cstr* 声明 const char* 入参")
	}

	// 1. 若存在 gcc，使用真实 C 代码包含生成的 libchaoxing.h 并开启 -Wwrite-strings -Werror 链接运行，
	// 验证头文件 const char* 洁净化、ABI 符号以及 chaoxing_set_event_sink 同步等待屏障（防并发 UAF）。
	if cc, err := exec.LookPath("gcc"); err == nil {
		cSrc := filepath.Join(tmpDir, "smoke.c")
		cBin := filepath.Join(tmpDir, "smoke")
		cCode := `#define _POSIX_C_SOURCE 200809L
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include "libchaoxing.h"

typedef struct {
    pthread_mutex_t mu;
    pthread_cond_t cond;
    int entered;
    int freed;
    int saw_freed;
} event_sync_ctx;

static int fail_transport(
    const char* req_json,
    int req_len,
    char** out_resp,
    int* out_len,
    chaoxing_buf_free_fn* out_free_fn,
    void* user_data
) {
    (void)req_json;
    (void)req_len;
    (void)out_resp;
    (void)out_len;
    (void)out_free_fn;
    (void)user_data;
    return 1;
}

static void slow_event_cb(const char* event_json, int event_len, void* user_data) {
    event_sync_ctx* ctx = (event_sync_ctx*)user_data;
    struct timespec ts;
    (void)event_json;
    (void)event_len;
    if (ctx == NULL) {
        return;
    }
    pthread_mutex_lock(&ctx->mu);
    if (ctx->freed) {
        ctx->saw_freed = 1;
        pthread_mutex_unlock(&ctx->mu);
        return;
    }
    ctx->entered = 1;
    pthread_cond_broadcast(&ctx->cond);
    pthread_mutex_unlock(&ctx->mu);

    ts.tv_sec = 0;
    ts.tv_nsec = 60000000L;
    nanosleep(&ts, NULL);

    pthread_mutex_lock(&ctx->mu);
    if (ctx->freed) {
        ctx->saw_freed = 1;
    }
    pthread_mutex_unlock(&ctx->mu);
}

static long long extract_handle(const char* json) {
    const char* p = strstr(json, "\"handle\":");
    if (p == NULL) {
        return -1;
    }
    return strtoll(p + 9, NULL, 10);
}

int main(void) {
    char* ver = chaoxing_version();
    if (ver == NULL || strstr(ver, "\"schema_version\":\"v1\"") == NULL) {
        fprintf(stderr, "invalid version: %s\n", ver ? ver : "NULL");
        return 1;
    }
    chaoxing_free_string(ver);

    char* created = chaoxing_create_engine("{\"capabilities\":{\"allow_read\":true}}");
    if (created == NULL || strstr(created, "\"ok\":true") == NULL) {
        fprintf(stderr, "create failed: %s\n", created ? created : "NULL");
        return 2;
    }
    long long h1 = extract_handle(created);
    chaoxing_free_string(created);

    char* inv = chaoxing_invoke(h1, "c-smoke", "meta.info", "{}");
    if (inv == NULL || strstr(inv, "\"provider\":\"chaoxing\"") == NULL) {
        fprintf(stderr, "invoke failed: %s\n", inv ? inv : "NULL");
        return 3;
    }
    chaoxing_free_string(inv);

    char* closed = chaoxing_close_engine(h1);
    if (closed == NULL || strstr(closed, "\"closed\":true") == NULL) {
        fprintf(stderr, "close failed: %s\n", closed ? closed : "NULL");
        return 4;
    }
    chaoxing_free_string(closed);
    chaoxing_free_string(NULL);

    /* 验证 chaoxing_set_event_sink 在途回调同步屏障：解绑返回后绝不允许旧回调继续访问 user_data */
    event_sync_ctx* uctx = (event_sync_ctx*)calloc(1, sizeof(event_sync_ctx));
    pthread_mutex_init(&uctx->mu, NULL);
    pthread_cond_init(&uctx->cond, NULL);

    char* created2 = chaoxing_create_engine_with_hooks(
        "{\"capabilities\":{\"allow_read\":true},\"network\":{\"allowed_hosts\":[\"127.0.0.1\"],\"allow_private_networks\":true}}",
        fail_transport,
        NULL,
        slow_event_cb,
        uctx
    );
    if (created2 == NULL || strstr(created2, "\"ok\":true") == NULL) {
        fprintf(stderr, "create2 failed: %s\n", created2 ? created2 : "NULL");
        return 5;
    }
    long long h2 = extract_handle(created2);
    chaoxing_free_string(created2);

    char* started = chaoxing_start_job(
        h2,
        "job.course.discover",
        "{\"session\":{\"cookies\":[{\"name\":\"UID\",\"value\":\"1\",\"domain\":\"127.0.0.1\",\"path\":\"/\"}],\"authorized_by_user\":true},\"course\":{\"course_id\":\"1\",\"class_id\":\"2\",\"cpi\":\"3\"}}"
    );
    if (started == NULL || strstr(started, "\"ok\":true") == NULL) {
        fprintf(stderr, "start_job failed: %s\n", started ? started : "NULL");
        return 6;
    }
    chaoxing_free_string(started);

    pthread_mutex_lock(&uctx->mu);
    while (!uctx->entered) {
        pthread_cond_wait(&uctx->cond, &uctx->mu);
    }
    pthread_mutex_unlock(&uctx->mu);

    char* detached = chaoxing_set_event_sink(h2, NULL, NULL);
    if (detached == NULL || strstr(detached, "\"attached\":false") == NULL) {
        fprintf(stderr, "detach sink failed: %s\n", detached ? detached : "NULL");
        return 7;
    }
    chaoxing_free_string(detached);

    pthread_mutex_lock(&uctx->mu);
    uctx->freed = 1;
    int saw_freed = uctx->saw_freed;
    pthread_mutex_unlock(&uctx->mu);

    struct timespec wait_ts = {0, 80000000L};
    nanosleep(&wait_ts, NULL);

    pthread_mutex_lock(&uctx->mu);
    saw_freed |= uctx->saw_freed;
    pthread_mutex_unlock(&uctx->mu);

    char* closed2 = chaoxing_close_engine(h2);
    chaoxing_free_string(closed2);

    pthread_cond_destroy(&uctx->cond);
    pthread_mutex_destroy(&uctx->mu);
    free(uctx);

    char* sf_status = chaoxing_secretfont_status();
    if (sf_status == NULL || strstr(sf_status, "\"embedded\":false") == NULL) {
        fprintf(stderr, "secretfont_status failed: %s\n", sf_status ? sf_status : "NULL");
        return 9;
    }
    chaoxing_free_string(sf_status);

    char* sf_rel = chaoxing_release_secretfont_ref();
    if (sf_rel == NULL || strstr(sf_rel, "\"released\":true") == NULL) {
        fprintf(stderr, "release_secretfont_ref failed: %s\n", sf_rel ? sf_rel : "NULL");
        return 10;
    }
    chaoxing_free_string(sf_rel);

    if (saw_freed) {
        fprintf(stderr, "event callback accessed user_data after chaoxing_set_event_sink returned\n");
        return 8;
    }
    return 0;
}
`
		if err := os.WriteFile(cSrc, []byte(cCode), 0o600); err != nil {
			t.Fatal(err)
		}
		compileCmd := exec.Command(cc, "-Wall", "-Wextra", "-Wwrite-strings", "-Werror", "-pthread", "-I", tmpDir, cSrc, "-L", tmpDir, "-lchaoxing", "-Wl,-rpath,"+tmpDir, "-o", cBin)
		if out, err := compileCmd.CombinedOutput(); err != nil {
			t.Fatalf("编译 C 冒烟程序失败: %v\n%s", err, string(out))
		}
		runCmd := exec.Command(cBin)
		if out, err := runCmd.CombinedOutput(); err != nil {
			t.Fatalf("运行 C 冒烟程序失败: %v\n%s", err, string(out))
		}
	}

	// 2. 若存在 python3，使用 ctypes 加载真实动态库并注册 C 函数指针 HostTransport 与 EventSink，跑通端到端桥接调用。
	if py, err := exec.LookPath("python3"); err == nil {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/courses":
				io.WriteString(w, `<li class="course"><a href="/visit/stucoursemiddle?courseid=77&clazzid=88&cpi=99">进入</a><span class="course-name" title="FFI课程"></span></li>`)
			case "/catalog":
				io.WriteString(w, `<div class="chapter_item" onclick="toOld('77','101','88')"><span class="catalog_name">FFI章</span></div>`)
			case "/study":
				io.WriteString(w, `<div id="prev_tab"><ul><li cardid="c1"></li></ul></div><input id="cardcount" value="0">`)
			case "/cards":
				io.WriteString(w, `<script>mArg={"attachments":[{"type":"video","jobid":"j77","objectId":"o77","isPassed":false}]};</script>`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		pyScript := filepath.Join(tmpDir, "ffi_test.py")
		pyCode := `import base64, ctypes, json, ssl, sys, urllib.request

lib_path, server_url, ref_path = sys.argv[1], sys.argv[2], sys.argv[3]
lib = ctypes.CDLL(lib_path)

BUF_FREE_FN = ctypes.CFUNCTYPE(None, ctypes.c_void_p, ctypes.c_void_p)
TRANSPORT_FN = ctypes.CFUNCTYPE(
    ctypes.c_int,
    ctypes.c_char_p,
    ctypes.c_int,
    ctypes.POINTER(ctypes.c_char_p),
    ctypes.POINTER(ctypes.c_int),
    ctypes.POINTER(BUF_FREE_FN),
    ctypes.c_void_p,
)
CACHE_LOAD_FN = ctypes.CFUNCTYPE(
    ctypes.c_int,
    ctypes.c_char_p,
    ctypes.POINTER(ctypes.c_char_p),
    ctypes.POINTER(ctypes.c_int),
    ctypes.POINTER(BUF_FREE_FN),
    ctypes.c_void_p,
)
CACHE_STORE_FN = ctypes.CFUNCTYPE(
    ctypes.c_int,
    ctypes.c_char_p,
    ctypes.c_char_p,
    ctypes.c_int,
    ctypes.c_void_p,
)
EVENT_FN = ctypes.CFUNCTYPE(None, ctypes.c_char_p, ctypes.c_int, ctypes.c_void_p)

lib.chaoxing_create_engine_with_hooks.argtypes = [ctypes.c_char_p, TRANSPORT_FN, ctypes.c_void_p, EVENT_FN, ctypes.c_void_p]
lib.chaoxing_create_engine_with_hooks.restype = ctypes.c_void_p
lib.chaoxing_create_engine_ex.argtypes = [
    ctypes.c_char_p,
    TRANSPORT_FN, ctypes.c_void_p,
    CACHE_LOAD_FN, CACHE_STORE_FN, ctypes.c_void_p,
    EVENT_FN, ctypes.c_void_p,
]
lib.chaoxing_create_engine_ex.restype = ctypes.c_void_p
lib.chaoxing_invoke.argtypes = [ctypes.c_int64, ctypes.c_char_p, ctypes.c_char_p, ctypes.c_char_p]
lib.chaoxing_invoke.restype = ctypes.c_void_p
lib.chaoxing_start_job.argtypes = [ctypes.c_int64, ctypes.c_char_p, ctypes.c_char_p]
lib.chaoxing_start_job.restype = ctypes.c_void_p
lib.chaoxing_poll_events.argtypes = [ctypes.c_int64, ctypes.c_char_p, ctypes.c_int64, ctypes.c_int64]
lib.chaoxing_poll_events.restype = ctypes.c_void_p
lib.chaoxing_close_engine.argtypes = [ctypes.c_int64]
lib.chaoxing_close_engine.restype = ctypes.c_void_p
lib.chaoxing_secretfont_status.argtypes = []
lib.chaoxing_secretfont_status.restype = ctypes.c_void_p
lib.chaoxing_load_secretfont_ref_file.argtypes = [ctypes.c_char_p]
lib.chaoxing_load_secretfont_ref_file.restype = ctypes.c_void_p
lib.chaoxing_load_secretfont_ref_bytes.argtypes = [ctypes.c_void_p, ctypes.c_int]
lib.chaoxing_load_secretfont_ref_bytes.restype = ctypes.c_void_p
lib.chaoxing_release_secretfont_ref.argtypes = []
lib.chaoxing_release_secretfont_ref.restype = ctypes.c_void_p
lib.chaoxing_free_string.argtypes = [ctypes.c_void_p]
lib.chaoxing_free_string.restype = None

def take_json(ptr):
    assert ptr, "null response pointer"
    try:
        raw = ctypes.cast(ptr, ctypes.c_char_p).value.decode("utf-8")
        return json.loads(raw)
    finally:
        lib.chaoxing_free_string(ptr)

ssl_ctx = ssl._create_unverified_context()
buffers = {}

@BUF_FREE_FN
def on_free(ptr, _ud):
    buffers.pop(ptr, None)

@TRANSPORT_FN
def on_transport(req_ptr, req_len, out_resp, out_len, out_free, _ud):
    req = json.loads(ctypes.string_at(req_ptr, req_len).decode("utf-8"))
    body = base64.b64decode(req["body"]) if req.get("body") else None
    headers = {k: ", ".join(v) for k, v in (req.get("headers") or {}).items()}
    http_req = urllib.request.Request(req["url"], data=body, headers=headers, method=req["method"])
    with urllib.request.urlopen(http_req, context=ssl_ctx) as resp:
        data = resp.read()
        resp_headers = {}
        for k, v in resp.getheaders():
            resp_headers.setdefault(k, []).append(v)
        payload = json.dumps({
            "status_code": resp.status,
            "final_url": req["url"],
            "headers": resp_headers,
            "body": base64.b64encode(data).decode("ascii"),
        }).encode("utf-8")
    buf = ctypes.create_string_buffer(payload, len(payload))
    addr = ctypes.addressof(buf)
    buffers[addr] = buf
    out_resp[0] = ctypes.cast(buf, ctypes.c_char_p)
    out_len[0] = len(payload)
    out_free[0] = on_free
    return 0

events = []
@EVENT_FN
def on_event(ev_ptr, ev_len, _ud):
    events.append(json.loads(ctypes.string_at(ev_ptr, ev_len).decode("utf-8")))

cfg = json.dumps({
    "capabilities": {"allow_read": True},
    "network": {"allowed_hosts": ["127.0.0.1"], "allow_private_networks": True},
    "pacing": {"request_interval_ms": 50},
    "endpoints": {
        "course_list": server_url + "/courses",
        "catalog": server_url + "/catalog",
        "study": server_url + "/study",
        "cards": server_url + "/cards",
    },
}).encode("utf-8")

created = take_json(lib.chaoxing_create_engine_with_hooks(cfg, on_transport, None, on_event, None))
assert created["ok"], created
handle = created["data"]["handle"]

sess = {
    "cookies": [{"name": "UID", "value": "u77", "domain": "127.0.0.1", "path": "/"}],
    "user_agent": "python-ffi",
    "authorized_by_user": True,
}
courses = take_json(lib.chaoxing_invoke(handle, b"py-1", b"course.list", json.dumps({"session": sess}).encode("utf-8")))
assert courses["ok"] and len(courses["data"]["courses"]) == 1, courses
assert courses["data"]["courses"][0]["title"] == "FFI课程", courses

job_params = json.dumps({"session": sess, "course": {"course_id": "77", "class_id": "88", "cpi": "99"}}).encode("utf-8")
started = take_json(lib.chaoxing_start_job(handle, b"job.course.discover", job_params))
assert started["ok"], started
job_id = started["data"]["job_id"].encode("utf-8")

seq = 0
for _ in range(10):
    polled = take_json(lib.chaoxing_poll_events(handle, job_id, seq, 2000))
    assert polled["ok"], polled
    seq = polled["data"]["last_seq"]
    if polled["data"]["done"]:
        assert polled["data"]["status"] == "completed", polled
        break
else:
    raise AssertionError("job did not complete")

closed = take_json(lib.chaoxing_close_engine(handle))
assert closed["ok"] and closed["data"]["closed"], closed
assert len(events) >= 2 and events[-1]["type"] == "completed", events
assert len(buffers) == 0, f"unreleased host buffers: {len(buffers)}"

# 边界回归（P1-2）：验证 out_len == 0 兼容 NUL 串、超 20 MiB 拒收与超 4096 错误文本截断且全部正确释放缓冲。
mode = {"kind": "nul_ok"}

@TRANSPORT_FN
def edge_transport(req_ptr, req_len, out_resp, out_len, out_free, _ud):
    req = json.loads(ctypes.string_at(req_ptr, req_len).decode("utf-8"))
    k = mode["kind"]
    if k == "nul_ok":
        html = '<li class="course"><a href="/visit/stucoursemiddle?courseid=77&clazzid=88&cpi=99">进入</a><span class="course-name" title="NUL课"></span></li>'
        payload = json.dumps({
            "status_code": 200,
            "final_url": req["url"],
            "headers": {"Content-Type": ["text/html"]},
            "body": base64.b64encode(html.encode("utf-8")).decode("ascii"),
        }).encode("utf-8") + b"\x00"
        buf = ctypes.create_string_buffer(payload, len(payload))
        buffers[ctypes.addressof(buf)] = buf
        out_resp[0] = ctypes.cast(buf, ctypes.c_char_p)
        out_len[0] = 0
        out_free[0] = on_free
        return 0
    if k == "nul_oversize":
        payload = b"A" * (20 * 1024 * 1024 + 64) + b"\x00"
        buf = ctypes.create_string_buffer(payload, len(payload))
        buffers[ctypes.addressof(buf)] = buf
        out_resp[0] = ctypes.cast(buf, ctypes.c_char_p)
        out_len[0] = 0
        out_free[0] = on_free
        return 0
    if k == "err_long_explicit":
        payload = b"ERR-HEAD-" + b"X" * 5000
        buf = ctypes.create_string_buffer(payload, len(payload))
        buffers[ctypes.addressof(buf)] = buf
        out_resp[0] = ctypes.cast(buf, ctypes.c_char_p)
        out_len[0] = len(payload)
        out_free[0] = on_free
        return 1
    if k == "err_long_nul":
        payload = b"NUL-ERR-" + b"Y" * 5000 + b"\x00"
        buf = ctypes.create_string_buffer(payload, len(payload))
        buffers[ctypes.addressof(buf)] = buf
        out_resp[0] = ctypes.cast(buf, ctypes.c_char_p)
        out_len[0] = 0
        out_free[0] = on_free
        return 1
    return 1

created_edge = take_json(lib.chaoxing_create_engine_with_hooks(cfg, edge_transport, None, EVENT_FN(0), None))
assert created_edge["ok"], created_edge
eh = created_edge["data"]["handle"]

res_nul = take_json(lib.chaoxing_invoke(eh, b"e1", b"course.list", json.dumps({"session": sess}).encode("utf-8")))
assert res_nul["ok"] and res_nul["data"]["courses"][0]["title"] == "NUL课", res_nul

mode["kind"] = "nul_oversize"
res_over = take_json(lib.chaoxing_invoke(eh, b"e2", b"course.list", json.dumps({"session": sess}).encode("utf-8")))
assert (not res_over["ok"]) and res_over["error"]["code"] == "upstream.response_too_large", res_over

mode["kind"] = "err_long_explicit"
res_err1 = take_json(lib.chaoxing_invoke(eh, b"e3", b"course.list", json.dumps({"session": sess}).encode("utf-8")))
assert (not res_err1["ok"]) and res_err1["error"]["code"] == "upstream.interrupted", res_err1

mode["kind"] = "err_long_nul"
res_err2 = take_json(lib.chaoxing_invoke(eh, b"e4", b"course.list", json.dumps({"session": sess}).encode("utf-8")))
assert (not res_err2["ok"]) and res_err2["error"]["code"] == "upstream.interrupted", res_err2

closed_edge = take_json(lib.chaoxing_close_engine(eh))
assert closed_edge["ok"], closed_edge
assert len(buffers) == 0, f"unreleased edge buffers: {len(buffers)}"

# 验证 chaoxing_create_engine_ex 的 HostCache 读写回调及缓冲释放，以及全局字形参考库 C 接口。
cache_store = {}
cache_stats = {"loads": 0, "hits": 0, "stores": 0}

@CACHE_LOAD_FN
def on_cache_load(key_ptr, out_entry, out_len, out_free, _ud):
    cache_stats["loads"] += 1
    key = key_ptr.decode("utf-8")
    val = cache_store.get(key)
    if val is None:
        return 1
    cache_stats["hits"] += 1
    buf = ctypes.create_string_buffer(val, len(val))
    buffers[ctypes.addressof(buf)] = buf
    out_entry[0] = ctypes.cast(buf, ctypes.c_char_p)
    out_len[0] = len(val)
    out_free[0] = on_free
    return 0

@CACHE_STORE_FN
def on_cache_store(key_ptr, entry_ptr, entry_len, _ud):
    cache_stats["stores"] += 1
    cache_store[key_ptr.decode("utf-8")] = ctypes.string_at(entry_ptr, entry_len)
    return 0

created_ex = take_json(lib.chaoxing_create_engine_ex(cfg, on_transport, None, on_cache_load, on_cache_store, None, EVENT_FN(0), None))
assert created_ex["ok"], created_ex
exh = created_ex["data"]["handle"]
disc_params = json.dumps({"session": sess, "course": {"course_id": "77", "class_id": "88", "cpi": "99"}}).encode("utf-8")
d1 = take_json(lib.chaoxing_invoke(exh, b"disc-1", b"course.discover", disc_params))
assert d1["ok"], d1
assert take_json(lib.chaoxing_close_engine(exh))["ok"]

# 重建全新引擎共享同一宿主缓存字典，验证冷启动命中 on_cache_load 且缓冲全部释放。
created_ex2 = take_json(lib.chaoxing_create_engine_ex(cfg, on_transport, None, on_cache_load, on_cache_store, None, EVENT_FN(0), None))
assert created_ex2["ok"], created_ex2
exh2 = created_ex2["data"]["handle"]
d2 = take_json(lib.chaoxing_invoke(exh2, b"disc-2", b"course.discover", disc_params))
assert d2["ok"], d2
assert cache_stats["stores"] >= 1 and cache_stats["hits"] >= 1, cache_stats
assert take_json(lib.chaoxing_close_engine(exh2))["ok"]
assert len(buffers) == 0, f"unreleased cache buffers: {len(buffers)}"

# 验证全局字形参考库文件加载、字节流加载、状态查询与释放。
loaded_file = take_json(lib.chaoxing_load_secretfont_ref_file(ref_path.encode("utf-8")))
assert loaded_file["ok"] and loaded_file["data"]["entry_count"] > 0, loaded_file
st1 = take_json(lib.chaoxing_secretfont_status())
assert st1["ok"] and st1["data"]["default_loaded"] is True, st1
assert take_json(lib.chaoxing_release_secretfont_ref())["ok"]
st2 = take_json(lib.chaoxing_secretfont_status())
assert st2["ok"] and st2["data"]["default_loaded"] is False, st2

with open(ref_path, "rb") as fp:
    ref_bytes = fp.read()
rbuf = ctypes.create_string_buffer(ref_bytes, len(ref_bytes))
loaded_bytes = take_json(lib.chaoxing_load_secretfont_ref_bytes(ctypes.byref(rbuf), len(ref_bytes)))
assert loaded_bytes["ok"] and loaded_bytes["data"]["entry_count"] > 0, loaded_bytes
assert take_json(lib.chaoxing_release_secretfont_ref())["ok"]

print(json.dumps({"ok": True, "events": len(events)}))
`
		if err := os.WriteFile(pyScript, []byte(pyCode), 0o600); err != nil {
			t.Fatal(err)
		}
		refPath := filepath.Join("..", "internal", "secretfont", "secretfont_reference.bin.gz")
		pyCmd := exec.Command(py, pyScript, libPath, server.URL, refPath)
		out, err := pyCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Python ctypes FFI 端到端测试失败: %v\n%s", err, string(out))
		}
		var result struct {
			OK     bool `json:"ok"`
			Events int  `json:"events"`
		}
		if err := json.Unmarshal(out, &result); err != nil || !result.OK || result.Events < 2 {
			t.Fatalf("Python FFI 输出异常: %s", string(out))
		}
	}
}
