// Package mobile 提供面向 Android（Kotlin/Java AAR）与 iOS（Swift XCFramework）的 gomobile bind 极简绑定层。
//
// 本包严格遵守 gomobile 类型子集约束，全部导出接口仅使用 string、[]byte、int64、bool、error
// 及本包内的扁平结构体与回调接口，零协议实现重复，底层全部委托给 bridge 包。
package mobile

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/onprs/ByebyeOCS-Chaoxing/bridge"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
	"github.com/onprs/ByebyeOCS-Chaoxing/secretfont"
)

// HostTransport 允许 Android OkHttp / Cronet 或 iOS URLSession 接管单跳 HTTP 请求。
// 实现方必须关闭底层自动重定向（例如 OkHttp followRedirects(false)），重定向、白名单、
// Cookie 轮换与自适应限流仍由 Go 内核统一控制。
type HostTransport interface {
	DoJSON(reqJSON []byte) ([]byte, error)
}

// HostCache 允许移动端使用 Room / DataStore / SQLite 持久化章节卡片页码目录缓存。
// 未命中时 LoadCardIndexesJSON 应返回空字节数组与 nil 错误。
type HostCache interface {
	LoadCardIndexesJSON(key string) ([]byte, error)
	StoreCardIndexesJSON(key string, entryJSON []byte) error
}

// EventSink 接收后台托管任务（StartJob）产生的有序 JSON 事件实时推送。
// 回调内应仅执行轻量投递或入队，避免在回调线程同步重入 Engine.Close()。
type EventSink interface {
	OnEvent(eventJSON []byte)
}

// Hooks 聚合移动端可选注入的宿主传输、缓存与事件回调实现；任意字段均可为 nil。
type Hooks struct {
	Transport HostTransport
	Cache     HostCache
	EventSink EventSink
}

// Engine 是面向移动端的运行时实例封装，绑定独立的限流器、缓存、外置字形参考库与任务调度器。
type Engine struct {
	inner *bridge.Engine
}

type transportAdapter struct {
	host HostTransport
}

func (a transportAdapter) DoJSON(reqJSON []byte) ([]byte, error) {
	// 复制切片避免跨 JNI/ObjC 边界共享底层数组。
	resp, err := a.host.DoJSON(bytes.Clone(reqJSON))
	if err != nil {
		return nil, err
	}
	return bytes.Clone(resp), nil
}

type cacheAdapter struct {
	host HostCache
}

func (a cacheAdapter) LoadCardIndexesJSON(key string) ([]byte, error) {
	data, err := a.host.LoadCardIndexesJSON(key)
	if err != nil {
		return nil, err
	}
	return bytes.Clone(data), nil
}

func (a cacheAdapter) StoreCardIndexesJSON(key string, entryJSON []byte) error {
	return a.host.StoreCardIndexesJSON(key, bytes.Clone(entryJSON))
}

type sinkAdapter struct {
	sink EventSink
}

func (a sinkAdapter) OnEvent(eventJSON []byte) {
	a.sink.OnEvent(bytes.Clone(eventJSON))
}

// NewEngine 使用 JSON 配置与可选宿主 Hooks 创建移动端协议引擎。
// configJSON 为空时采用默认安全配置（全部主动能力默认关闭）。
func NewEngine(configJSON string, hooks *Hooks) (*Engine, error) {
	var bridgeHooks bridge.HostHooks
	if hooks != nil {
		if hooks.Transport != nil {
			bridgeHooks.Transport = transportAdapter{host: hooks.Transport}
		}
		if hooks.Cache != nil {
			bridgeHooks.Cache = cacheAdapter{host: hooks.Cache}
		}
		if hooks.EventSink != nil {
			bridgeHooks.EventSink = sinkAdapter{sink: hooks.EventSink}
		}
	}
	eng, err := bridge.NewEngine([]byte(configJSON), bridgeHooks)
	if err != nil {
		return nil, err
	}
	return &Engine{inner: eng}, nil
}

// Invoke 执行单次同步、分步或离线命令，返回标准 v1 JSON 信封字符串。
// 传入非空 callID 时可从另一协程/线程调用 Cancel(callID) 中断。
func (e *Engine) Invoke(callID string, method string, paramsJSON string) string {
	return string(e.InvokeBytes(callID, method, []byte(paramsJSON)))
}

// InvokeBytes 执行单次命令并返回 UTF-8 JSON 信封字节切片（适合大 HTML 或二进制 Base64 载荷）。
func (e *Engine) InvokeBytes(callID string, method string, paramsJSON []byte) []byte {
	if e == nil || e.inner == nil {
		return bridge.MarshalError(protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "移动端引擎未初始化"))
	}
	return bytes.Clone(e.inner.Invoke(callID, method, bytes.Clone(paramsJSON)))
}

// Cancel 按 callID 或 jobID 取消在途调用或托管后台任务，返回标准 v1 JSON 信封。
func (e *Engine) Cancel(id string) string {
	if e == nil || e.inner == nil {
		return string(bridge.MarshalError(protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "移动端引擎未初始化")))
	}
	return string(e.inner.Cancel(id))
}

// StartJob 启动托管后台异步任务（如 job.media.run / job.course.discover），立即返回含 job_id 的 v1 信封。
func (e *Engine) StartJob(method string, paramsJSON string) string {
	if e == nil || e.inner == nil {
		return string(bridge.MarshalError(protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "移动端引擎未初始化")))
	}
	return string(e.inner.StartJob(method, []byte(paramsJSON)))
}

// PollEvents 拉取后台任务序号大于 afterSeq 的增量事件，waitMs 为长轮询等待毫秒数（上限 30000）。
func (e *Engine) PollEvents(jobID string, afterSeq int64, waitMs int64) string {
	if e == nil || e.inner == nil {
		return string(bridge.MarshalError(protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "移动端引擎未初始化")))
	}
	return string(e.inner.PollEvents(jobID, afterSeq, waitMs))
}

// SetEventSink 动态更新或清除后台任务事件推送回调；传 nil 仅保留 PollEvents 拉取模式。
func (e *Engine) SetEventSink(sink EventSink) {
	if e == nil || e.inner == nil {
		return
	}
	if sink == nil {
		e.inner.SetEventSink(nil)
		return
	}
	e.inner.SetEventSink(sinkAdapter{sink: sink})
}

// Close 取消所有在途调用与后台任务并释放底层连接池及引擎级字形参考库引用。
func (e *Engine) Close() {
	if e == nil || e.inner == nil {
		return
	}
	e.inner.Close()
}

// SchemaVersion 返回当前跨语言桥接契约版本号（如 "v1"）。
func SchemaVersion() string {
	return bridge.SchemaVersion
}

// SupportedMethodsJSON 返回包含同步方法列表与后台任务方法列表的 JSON 字符串。
func SupportedMethodsJSON() string {
	raw, _ := json.Marshal(map[string]any{
		"schema_version": bridge.SchemaVersion,
		"methods":        bridge.SupportedMethods(),
		"job_methods":    bridge.SupportedJobMethods(),
	})
	return string(raw)
}

// LoadDefaultSecretFontReferenceFile 从移动端本地路径（如 filesDir 解压后的参考文件）加载全局默认字形参考库。
func LoadDefaultSecretFontReferenceFile(path string) error {
	if path == "" {
		return errors.New("字形参考库文件路径不能为空")
	}
	ref, err := secretfont.LoadReferenceFile(path)
	if err != nil {
		return err
	}
	secretfont.SetDefaultReference(ref)
	return nil
}

// LoadDefaultSecretFontReferenceBytes 从字节流（如 Android AssetManager 读取的字节）加载全局默认字形参考库。
func LoadDefaultSecretFontReferenceBytes(gzData []byte) error {
	ref, err := secretfont.LoadReference(bytes.Clone(gzData))
	if err != nil {
		return err
	}
	secretfont.SetDefaultReference(ref)
	return nil
}

// ReleaseDefaultSecretFontReference 释放进程级默认字形参考库引用以便 GC 回收内存（适合 Android onTrimMemory）。
func ReleaseDefaultSecretFontReference() {
	secretfont.ReleaseDefaultReference()
}

// SecretFontStatusJSON 返回当前进程密文字体参考库的嵌入与加载状态 JSON，不触发延迟解析。
func SecretFontStatusJSON() string {
	raw, _ := json.Marshal(secretfont.CurrentStatus())
	return string(raw)
}
