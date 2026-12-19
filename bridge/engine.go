package bridge

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"sync/atomic"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
	"github.com/onprs/ByebyeOCS-Chaoxing/secretfont"
)

type activeCall struct {
	token  uint64
	cancel context.CancelFunc
}

// Engine 是面向跨语言边界的单一运行时实例，封装统一客户端、调用取消表、托管任务与参考库生命周期。
type Engine struct {
	client *chaoxing.Client

	baseCtx    context.Context
	baseCancel context.CancelFunc

	// lifeMu 协调 closed 状态切换与 Invoke/StartJob 的 wg.Add(1)，防止 Close 竞态与 WaitGroup panic。
	lifeMu sync.RWMutex
	closed bool

	callsMu sync.Mutex
	calls   map[string]activeCall

	jobsMu   sync.Mutex
	jobs     map[string]*managedJob
	jobOrder []string

	sinkMu sync.RWMutex
	sink   EventSink

	sfMu  sync.RWMutex
	sfRef *secretfont.Reference

	seqGen atomic.Uint64
	wg     sync.WaitGroup
}

// NewEngine 使用 JSON 配置与可选宿主扩展钩子创建跨语言桥接引擎。
func NewEngine(configJSON []byte, hooks HostHooks) (*Engine, error) {
	var opts chaoxing.ClientOptions
	if trimmed := strings.TrimSpace(string(configJSON)); trimmed != "" && trimmed != "null" {
		if err := decodeStrictJSON(trimmed, &opts); err != nil {
			return nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeInvalidConfig, "引擎配置 JSON 无效: "+err.Error())
		}
	}
	switch {
	case hooks.GoTransport != nil:
		opts.Transport = hooks.GoTransport
	case hooks.Transport != nil:
		opts.Transport = hostTransportAdapter{host: hooks.Transport}
	}
	switch {
	case hooks.GoCache != nil:
		opts.ResourceCache = hooks.GoCache
	case hooks.Cache != nil:
		opts.ResourceCache = hostCacheAdapter{host: hooks.Cache}
	}
	if hooks.Now != nil {
		opts.Now = hooks.Now
	}
	if hooks.Wait != nil {
		opts.Wait = hooks.Wait
	}
	client, err := chaoxing.NewClient(opts)
	if err != nil {
		return nil, err
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Engine{
		client:     client,
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
		calls:      map[string]activeCall{},
		jobs:       map[string]*managedJob{},
		sink:       hooks.EventSink,
		sfRef:      client.SecretFontReference(),
	}, nil
}

func decodeStrictJSON(raw string, target any) error {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	return nil
}

// SetEventSink 动态更新托管任务事件的推送回调，传 nil 则关闭推送仅保留 PollEvents 拉取。
func (e *Engine) SetEventSink(sink EventSink) {
	e.sinkMu.Lock()
	e.sink = sink
	e.sinkMu.Unlock()
}

func (e *Engine) eventSink() EventSink {
	e.sinkMu.RLock()
	sink := e.sink
	e.sinkMu.RUnlock()
	return sink
}

// Close 取消所有在途调用与后台任务、等待全部执行退出并释放底层连接池与字形参考库引用。
func (e *Engine) Close() {
	e.lifeMu.Lock()
	if e.closed {
		e.lifeMu.Unlock()
		return
	}
	e.closed = true
	e.baseCancel()

	e.callsMu.Lock()
	for id, call := range e.calls {
		call.cancel()
		delete(e.calls, id)
	}
	e.callsMu.Unlock()

	e.jobsMu.Lock()
	for _, job := range e.jobs {
		job.cancel()
	}
	e.jobsMu.Unlock()
	e.lifeMu.Unlock()

	e.wg.Wait()
	e.sfMu.Lock()
	e.sfRef = nil
	e.sfMu.Unlock()
	e.client.ReleaseSecretFontReference()
	e.client.Close()
}

// Cancel 按 callID 或 jobID 取消在途调用或托管异步任务，返回标准 v1 信封 JSON。
func (e *Engine) Cancel(id string) []byte {
	cancelled := false
	e.callsMu.Lock()
	if call, ok := e.calls[id]; ok {
		call.cancel()
		delete(e.calls, id)
		cancelled = true
	}
	e.callsMu.Unlock()

	if !cancelled {
		e.jobsMu.Lock()
		if job, ok := e.jobs[id]; ok {
			job.cancel()
			cancelled = true
		}
		e.jobsMu.Unlock()
	}
	return MarshalOK(map[string]any{
		"id":        id,
		"cancelled": cancelled,
	})
}

func (e *Engine) beginCall(parent context.Context, callID string) (context.Context, func(), error) {
	if parent == nil {
		parent = context.Background()
	}
	e.lifeMu.RLock()
	if e.closed {
		e.lifeMu.RUnlock()
		return nil, nil, protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "桥接引擎已关闭")
	}
	ctx, cancel := context.WithCancel(parent)
	stopBase := context.AfterFunc(e.baseCtx, cancel)
	var token uint64
	if callID != "" {
		token = e.seqGen.Add(1)
		e.callsMu.Lock()
		if _, exists := e.calls[callID]; exists {
			e.callsMu.Unlock()
			e.lifeMu.RUnlock()
			stopBase()
			cancel()
			return nil, nil, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "重复的 call_id 正在执行中: "+callID)
		}
		e.calls[callID] = activeCall{token: token, cancel: cancel}
		e.callsMu.Unlock()
	}
	e.wg.Add(1)
	e.lifeMu.RUnlock()

	return ctx, func() {
		if callID != "" {
			e.callsMu.Lock()
			if cur, exists := e.calls[callID]; exists && cur.token == token {
				delete(e.calls, callID)
			}
			e.callsMu.Unlock()
		}
		stopBase()
		cancel()
		e.wg.Done()
	}, nil
}

func (e *Engine) currentSecretFontRef() *secretfont.Reference {
	e.sfMu.RLock()
	ref := e.sfRef
	e.sfMu.RUnlock()
	return ref
}
