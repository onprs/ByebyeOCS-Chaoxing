package bridge

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

// Registry 以整数句柄管理多个 Engine 实例，专为 gomobile bind 与 C-ABI 共享库等无指针句柄边界设计。
type Registry struct {
	next    atomic.Int64
	mu      sync.RWMutex
	engines map[int64]*Engine
}

// NewRegistry 创建独立的句柄注册表。
func NewRegistry() *Registry {
	return &Registry{engines: map[int64]*Engine{}}
}

var defaultRegistry = NewRegistry()

// DefaultRegistry 返回进程级默认引擎句柄注册表。
func DefaultRegistry() *Registry {
	return defaultRegistry
}

// CreateEngine 创建新引擎实例并注册整数句柄，返回句柄与标准 v1 信封 JSON。
func (r *Registry) CreateEngine(configJSON []byte, hooks HostHooks) (int64, []byte) {
	engine, err := NewEngine(configJSON, hooks)
	if err != nil {
		return 0, MarshalError(err)
	}
	handle := r.next.Add(1)
	r.mu.Lock()
	r.engines[handle] = engine
	r.mu.Unlock()
	return handle, MarshalOK(map[string]any{"handle": handle})
}

func (r *Registry) lookup(handle int64) (*Engine, bool) {
	r.mu.RLock()
	engine, ok := r.engines[handle]
	r.mu.RUnlock()
	return engine, ok
}

// CloseEngine 关闭并移除指定句柄对应的引擎。
func (r *Registry) CloseEngine(handle int64) []byte {
	r.mu.Lock()
	engine, ok := r.engines[handle]
	if ok {
		delete(r.engines, handle)
	}
	r.mu.Unlock()
	if !ok {
		return MarshalError(protocol.Fail(protocol.FailureInvalidTask, protocol.CodeBridgeHandleNotFound, "引擎句柄不存在"))
	}
	engine.Close()
	return MarshalOK(map[string]any{"closed": true})
}

// Invoke 向指定句柄的引擎分发命令。
func (r *Registry) Invoke(handle int64, callID, method string, paramsJSON []byte) []byte {
	return r.InvokeContext(context.Background(), handle, callID, method, paramsJSON)
}

// InvokeContext 向指定句柄的引擎分发命令，支持随 ctx 取消即时中止在途请求。
func (r *Registry) InvokeContext(ctx context.Context, handle int64, callID, method string, paramsJSON []byte) []byte {
	engine, ok := r.lookup(handle)
	if !ok {
		return MarshalError(protocol.Fail(protocol.FailureInvalidTask, protocol.CodeBridgeHandleNotFound, "引擎句柄不存在"))
	}
	return engine.InvokeContext(ctx, callID, method, paramsJSON)
}

// Cancel 取消指定句柄引擎中的在途调用或后台任务。
func (r *Registry) Cancel(handle int64, id string) []byte {
	engine, ok := r.lookup(handle)
	if !ok {
		return MarshalError(protocol.Fail(protocol.FailureInvalidTask, protocol.CodeBridgeHandleNotFound, "引擎句柄不存在"))
	}
	return engine.Cancel(id)
}

// StartJob 在指定句柄的引擎中启动后台异步任务。
func (r *Registry) StartJob(handle int64, method string, paramsJSON []byte) []byte {
	engine, ok := r.lookup(handle)
	if !ok {
		return MarshalError(protocol.Fail(protocol.FailureInvalidTask, protocol.CodeBridgeHandleNotFound, "引擎句柄不存在"))
	}
	return engine.StartJob(method, paramsJSON)
}

// PollEvents 拉取指定句柄引擎中后台任务的增量事件。
func (r *Registry) PollEvents(handle int64, jobID string, afterSeq, waitMs int64) []byte {
	return r.PollEventsContext(context.Background(), handle, jobID, afterSeq, waitMs)
}

// PollEventsContext 拉取指定句柄引擎中后台任务的增量事件，支持随 ctx 取消即时返回。
func (r *Registry) PollEventsContext(ctx context.Context, handle int64, jobID string, afterSeq, waitMs int64) []byte {
	engine, ok := r.lookup(handle)
	if !ok {
		return MarshalError(protocol.Fail(protocol.FailureInvalidTask, protocol.CodeBridgeHandleNotFound, "引擎句柄不存在"))
	}
	return engine.PollEventsContext(ctx, jobID, afterSeq, waitMs)
}

// SetEventSink 为指定句柄的引擎绑定事件推送回调。
func (r *Registry) SetEventSink(handle int64, sink EventSink) []byte {
	engine, ok := r.lookup(handle)
	if !ok {
		return MarshalError(protocol.Fail(protocol.FailureInvalidTask, protocol.CodeBridgeHandleNotFound, "引擎句柄不存在"))
	}
	engine.SetEventSink(sink)
	return MarshalOK(map[string]any{"attached": sink != nil})
}
