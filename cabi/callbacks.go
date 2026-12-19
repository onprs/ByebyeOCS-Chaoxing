//go:build cgo

package main

/*
#include <stdlib.h>
#include <stddef.h>
#include <stdint.h>

typedef void (*cabi_buf_free_fn)(void* ptr, void* user_data);
typedef int (*cabi_transport_fn)(
	const char* req_json,
	int req_len,
	char** out_resp,
	int* out_len,
	cabi_buf_free_fn* out_free_fn,
	void* user_data
);
typedef void (*cabi_event_fn)(const char* event_json, int event_len, void* user_data);

static int cabi_call_transport(
	void* fn_ptr,
	const char* req_json,
	int req_len,
	char** out_resp,
	int* out_len,
	void** out_free_fn,
	void* user_data
) {
	cabi_transport_fn fn = (cabi_transport_fn)fn_ptr;
	cabi_buf_free_fn free_fn = NULL;
	int rc = fn(req_json, req_len, out_resp, out_len, &free_fn, user_data);
	*out_free_fn = (void*)free_fn;
	return rc;
}

static void cabi_call_buf_free(void* free_fn_ptr, void* ptr, void* user_data) {
	if (free_fn_ptr != NULL && ptr != NULL) {
		cabi_buf_free_fn fn = (cabi_buf_free_fn)free_fn_ptr;
		fn(ptr, user_data);
	}
}

static void cabi_call_event(void* fn_ptr, const char* event_json, int event_len, void* user_data) {
	if (fn_ptr != NULL) {
		cabi_event_fn fn = (cabi_event_fn)fn_ptr;
		fn(event_json, event_len, user_data);
	}
}

static size_t cabi_strnlen(const char* s, size_t maxlen) {
	size_t n = 0;
	if (s == NULL) {
		return 0;
	}
	while (n < maxlen && s[n] != '\0') {
		n++;
	}
	return n;
}
*/
import "C"

import (
	"errors"
	"math"
	"sync"
	"unsafe"

	"github.com/onprs/ByebyeOCS-Chaoxing/bridge"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

const (
	maxCABIHostResponseBytes = 20 << 20 // 20 MiB 防御性硬上限（覆盖 12MiB 音频 Base64 JSON 膨胀）
	maxCABIErrorMessageBytes = 4096
)

func cstrToGo(s *C.char) string {
	if s == nil {
		return ""
	}
	return C.GoString(s)
}

func cstrToBytes(s *C.char) []byte {
	if s == nil {
		return nil
	}
	return []byte(C.GoString(s))
}

func bytesToCStr(b []byte) *C.char {
	if len(b) == 0 {
		return C.CString("")
	}
	return C.CString(string(b))
}

func freeCString(ptr *C.char) {
	if ptr != nil {
		C.free(unsafe.Pointer(ptr))
	}
}

type cHostTransport struct {
	fn       unsafe.Pointer
	userData unsafe.Pointer
}

func (t cHostTransport) DoJSON(reqJSON []byte) ([]byte, error) {
	if t.fn == nil {
		return nil, errors.New("宿主传输回调未设置")
	}
	if len(reqJSON) > math.MaxInt32 {
		return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "请求体超出 C-ABI 整数长度上限")
	}
	cReq := C.CString(string(reqJSON))
	defer C.free(unsafe.Pointer(cReq))

	var outResp *C.char
	var outLen C.int
	var outFree unsafe.Pointer

	rc := C.cabi_call_transport(t.fn, cReq, C.int(len(reqJSON)), &outResp, &outLen, &outFree, t.userData)
	defer func() {
		if outResp != nil && outFree != nil {
			C.cabi_call_buf_free(outFree, unsafe.Pointer(outResp), t.userData)
		}
	}()

	if rc != 0 {
		if outResp != nil {
			if outLen > 0 {
				n := int(outLen)
				if n > maxCABIErrorMessageBytes {
					n = maxCABIErrorMessageBytes
				}
				return nil, errors.New(string(C.GoBytes(unsafe.Pointer(outResp), C.int(n))))
			}
			if outLen == 0 {
				n := int(C.cabi_strnlen(outResp, maxCABIErrorMessageBytes))
				if n > 0 {
					return nil, errors.New(string(C.GoBytes(unsafe.Pointer(outResp), C.int(n))))
				}
			}
		}
		return nil, errors.New("宿主传输回调执行失败")
	}
	if outResp == nil {
		return nil, errors.New("宿主传输回调返回空响应")
	}
	if outLen < 0 || int(outLen) > maxCABIHostResponseBytes {
		return nil, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamResponseLimit, "宿主传输回调返回长度超出允许上限")
	}
	if outLen == 0 {
		// 兼容以 NUL 结尾且未显式填 out_len 的 C 字符串，使用有限长度扫描防止越界读与绕过 20 MiB 上限。
		n := int(C.cabi_strnlen(outResp, maxCABIHostResponseBytes+1))
		if n > maxCABIHostResponseBytes {
			return nil, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamResponseLimit, "宿主传输回调返回长度超出允许上限")
		}
		if n == 0 {
			return nil, errors.New("宿主传输回调返回空响应")
		}
		return C.GoBytes(unsafe.Pointer(outResp), C.int(n)), nil
	}
	return C.GoBytes(unsafe.Pointer(outResp), outLen), nil
}

// cEventSinkBox 使用 RWMutex 同步 OnEvent 与动态替换/解绑，确保 chaoxing_set_event_sink 返回时
// 所有使用旧回调和旧 user_data 的后台协程已完全退出，消除并发 Use-After-Free 风险。
type cEventSinkBox struct {
	mu       sync.RWMutex
	closed   bool
	fn       unsafe.Pointer
	userData unsafe.Pointer
}

func (b *cEventSinkBox) Set(fn, userData unsafe.Pointer) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false
	}
	b.fn = fn
	b.userData = userData
	return true
}

func (b *cEventSinkBox) Close() {
	b.mu.Lock()
	b.closed = true
	b.fn = nil
	b.userData = nil
	b.mu.Unlock()
}

func (b *cEventSinkBox) OnEvent(eventJSON []byte) {
	if len(eventJSON) == 0 || len(eventJSON) > math.MaxInt32 {
		return
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed || b.fn == nil {
		return
	}
	cEv := C.CString(string(eventJSON))
	defer C.free(unsafe.Pointer(cEv))
	C.cabi_call_event(b.fn, cEv, C.int(len(eventJSON)), b.userData)
}

var (
	sinkBoxesMu sync.Mutex
	sinkBoxes   = map[int64]*cEventSinkBox{}
)

func createEngineInternal(configJSON []byte, transportFn, transportUserData, eventFn, eventUserData unsafe.Pointer) *C.char {
	box := &cEventSinkBox{fn: eventFn, userData: eventUserData}
	hooks := bridge.HostHooks{
		EventSink: box,
	}
	if transportFn != nil {
		hooks.Transport = cHostTransport{fn: transportFn, userData: transportUserData}
	}
	handle, env := bridge.DefaultRegistry().CreateEngine(configJSON, hooks)
	if handle > 0 {
		sinkBoxesMu.Lock()
		sinkBoxes[handle] = box
		sinkBoxesMu.Unlock()
	}
	return bytesToCStr(env)
}

func setEventSinkInternal(handle int64, eventFn, userData unsafe.Pointer) *C.char {
	sinkBoxesMu.Lock()
	box, ok := sinkBoxes[handle]
	sinkBoxesMu.Unlock()
	if !ok {
		return bytesToCStr(bridge.MarshalError(protocol.Fail(protocol.FailureInvalidTask, protocol.CodeBridgeHandleNotFound, "引擎句柄不存在")))
	}
	// 在写锁下原子替换并等待所有旧回调执行完毕后再返回给宿主。
	if !box.Set(eventFn, userData) {
		return bytesToCStr(bridge.MarshalError(protocol.Fail(protocol.FailureInvalidTask, protocol.CodeBridgeHandleNotFound, "引擎句柄不存在")))
	}
	return bytesToCStr(bridge.MarshalOK(map[string]any{"attached": eventFn != nil}))
}

func closeEngineInternal(handle int64) *C.char {
	env := bridge.DefaultRegistry().CloseEngine(handle)
	sinkBoxesMu.Lock()
	box, ok := sinkBoxes[handle]
	if ok {
		delete(sinkBoxes, handle)
	}
	sinkBoxesMu.Unlock()
	if box != nil {
		box.Close()
	}
	return bytesToCStr(env)
}
