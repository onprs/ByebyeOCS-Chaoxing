//go:build cgo

// Command cabi 以 C-ABI 共享库形式（go build -buildmode=c-shared）导出 ByebyeOCS-Chaoxing 桥接内核，
// 供 Flutter (dart:ffi)、React Native、Python (ctypes)、Node.js (koffi/N-API)、Rust、C# 与 C/C++ 调用。
//
// 所有返回 char* 的导出函数均在 C 堆上分配 UTF-8 NUL 结尾 JSON 字符串，
// 调用方读取完毕后必须调用 chaoxing_free_string 释放内存。
// 禁止在任何宿主回调线程内同步重入 chaoxing_close_engine 或 chaoxing_set_event_sink。
package main

// #include <stdint.h>
//
// typedef const char chaoxing_cstr;
// typedef const unsigned char chaoxing_cbytes;
// typedef void (*chaoxing_buf_free_fn)(void* ptr, void* user_data);
//
// /*
//  * 宿主网络传输、缓存与事件回调契约：
//  * 1. 所有返回的 char* 必须由调用方调用 chaoxing_free_string 释放。
//  * 2. 禁止在任何宿主回调线程内同步重入 chaoxing_close_engine 或 chaoxing_set_event_sink。
//  * 3. chaoxing_cache_load_fn 命中返回 0 并写入 JSON 字节与长度；未命中返回 1（或 out_entry=NULL）；异常返回负值。
//  */
// typedef int (*chaoxing_transport_fn)(
// 	const char* req_json,
// 	int req_len,
// 	char** out_resp,
// 	int* out_len,
// 	chaoxing_buf_free_fn* out_free_fn,
// 	void* user_data
// );
//
// typedef int (*chaoxing_cache_load_fn)(
// 	const char* key,
// 	char** out_entry,
// 	int* out_len,
// 	chaoxing_buf_free_fn* out_free_fn,
// 	void* user_data
// );
//
// typedef int (*chaoxing_cache_store_fn)(
// 	const char* key,
// 	const char* entry_json,
// 	int entry_len,
// 	void* user_data
// );
//
// typedef void (*chaoxing_event_fn)(const char* event_json, int event_len, void* user_data);
import "C"

import (
	"encoding/json"
	"unsafe"

	"github.com/onprs/ByebyeOCS-Chaoxing/bridge"
)

//export chaoxing_version
func chaoxing_version() *C.char {
	raw, _ := json.Marshal(map[string]any{
		"schema_version": bridge.SchemaVersion,
		"methods":        bridge.SupportedMethods(),
		"job_methods":    bridge.SupportedJobMethods(),
	})
	return bytesToCStr(raw)
}

//export chaoxing_create_engine
func chaoxing_create_engine(configJSON *C.chaoxing_cstr) *C.char {
	return createEngineInternal(cstrToBytes(configJSON), nil, nil, nil, nil, nil, nil, nil)
}

//export chaoxing_create_engine_with_hooks
func chaoxing_create_engine_with_hooks(
	configJSON *C.chaoxing_cstr,
	transportFn C.chaoxing_transport_fn,
	transportUserData unsafe.Pointer,
	eventFn C.chaoxing_event_fn,
	eventUserData unsafe.Pointer,
) *C.char {
	return createEngineInternal(cstrToBytes(configJSON), unsafe.Pointer(transportFn), transportUserData, nil, nil, nil, unsafe.Pointer(eventFn), eventUserData)
}

//export chaoxing_create_engine_ex
func chaoxing_create_engine_ex(
	configJSON *C.chaoxing_cstr,
	transportFn C.chaoxing_transport_fn,
	transportUserData unsafe.Pointer,
	cacheLoadFn C.chaoxing_cache_load_fn,
	cacheStoreFn C.chaoxing_cache_store_fn,
	cacheUserData unsafe.Pointer,
	eventFn C.chaoxing_event_fn,
	eventUserData unsafe.Pointer,
) *C.char {
	return createEngineInternal(
		cstrToBytes(configJSON),
		unsafe.Pointer(transportFn),
		transportUserData,
		unsafe.Pointer(cacheLoadFn),
		unsafe.Pointer(cacheStoreFn),
		cacheUserData,
		unsafe.Pointer(eventFn),
		eventUserData,
	)
}

//export chaoxing_invoke
func chaoxing_invoke(handle C.int64_t, callID *C.chaoxing_cstr, method *C.chaoxing_cstr, paramsJSON *C.chaoxing_cstr) *C.char {
	env := bridge.DefaultRegistry().Invoke(int64(handle), cstrToGo(callID), cstrToGo(method), cstrToBytes(paramsJSON))
	return bytesToCStr(env)
}

//export chaoxing_cancel
func chaoxing_cancel(handle C.int64_t, id *C.chaoxing_cstr) *C.char {
	env := bridge.DefaultRegistry().Cancel(int64(handle), cstrToGo(id))
	return bytesToCStr(env)
}

//export chaoxing_start_job
func chaoxing_start_job(handle C.int64_t, method *C.chaoxing_cstr, paramsJSON *C.chaoxing_cstr) *C.char {
	env := bridge.DefaultRegistry().StartJob(int64(handle), cstrToGo(method), cstrToBytes(paramsJSON))
	return bytesToCStr(env)
}

//export chaoxing_poll_events
func chaoxing_poll_events(handle C.int64_t, jobID *C.chaoxing_cstr, afterSeq C.int64_t, waitMs C.int64_t) *C.char {
	env := bridge.DefaultRegistry().PollEvents(int64(handle), cstrToGo(jobID), int64(afterSeq), int64(waitMs))
	return bytesToCStr(env)
}

//export chaoxing_set_event_sink
func chaoxing_set_event_sink(handle C.int64_t, eventFn C.chaoxing_event_fn, userData unsafe.Pointer) *C.char {
	return setEventSinkInternal(int64(handle), unsafe.Pointer(eventFn), userData)
}

//export chaoxing_close_engine
func chaoxing_close_engine(handle C.int64_t) *C.char {
	return closeEngineInternal(int64(handle))
}

//export chaoxing_secretfont_status
func chaoxing_secretfont_status() *C.char {
	return secretFontStatusInternal()
}

//export chaoxing_load_secretfont_ref_file
func chaoxing_load_secretfont_ref_file(path *C.chaoxing_cstr) *C.char {
	return loadSecretFontRefFileInternal(cstrToGo(path))
}

//export chaoxing_load_secretfont_ref_bytes
func chaoxing_load_secretfont_ref_bytes(data *C.chaoxing_cbytes, dataLen C.int) *C.char {
	return loadSecretFontRefBytesInternal(unsafe.Pointer(data), int(dataLen))
}

//export chaoxing_release_secretfont_ref
func chaoxing_release_secretfont_ref() *C.char {
	return releaseSecretFontRefInternal()
}

//export chaoxing_free_string
func chaoxing_free_string(ptr *C.char) {
	freeCString(ptr)
}

func main() {}
