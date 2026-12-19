package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/onprs/ByebyeOCS-Chaoxing/bridge"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

type httpBridgeServer struct {
	reg           *bridge.Registry
	defaultHandle int64
	token         string
	maxBodyBytes  int64
	pollEventsFn  func(ctx context.Context, handle int64, jobID string, afterSeq, waitMs int64) []byte

	closeCtx    context.Context
	closeCancel context.CancelFunc

	mu       sync.Mutex
	closed   bool
	handles  map[int64]struct{}
	closeOne sync.Once
}

func newHTTPBridgeServer(defaultConfigJSON []byte, token string) (*httpBridgeServer, error) {
	reg := bridge.NewRegistry()
	handle, envRaw := reg.CreateEngine(defaultConfigJSON, bridge.HostHooks{})
	if handle <= 0 {
		_, protoErr := bridge.UnmarshalEnvelope[any](envRaw)
		if protoErr != nil {
			return nil, protoErr
		}
		return nil, errors.New("创建默认桥接引擎失败")
	}
	closeCtx, closeCancel := context.WithCancel(context.Background())
	return &httpBridgeServer{
		reg:           reg,
		defaultHandle: handle,
		token:         strings.TrimSpace(token),
		maxBodyBytes:  maxBridgeRequestBytes,
		pollEventsFn:  reg.PollEventsContext,
		closeCtx:      closeCtx,
		closeCancel:   closeCancel,
		handles:       map[int64]struct{}{handle: {}},
	}, nil
}

func (s *httpBridgeServer) Close() {
	s.closeOne.Do(func() {
		s.closeCancel()
		s.mu.Lock()
		s.closed = true
		ids := make([]int64, 0, len(s.handles))
		for id := range s.handles {
			ids = append(ids, id)
		}
		s.handles = map[int64]struct{}{}
		s.mu.Unlock()
		for _, id := range ids {
			_ = s.reg.CloseEngine(id)
		}
	})
}

func (s *httpBridgeServer) requestContext(r *http.Request) (context.Context, func()) {
	ctx, cancel := context.WithCancel(r.Context())
	stopClose := context.AfterFunc(s.closeCtx, cancel)
	return ctx, func() {
		stopClose()
		cancel()
	}
}

func (s *httpBridgeServer) resolveHandle(handle int64) (int64, *protocol.Error) {
	if handle < 0 {
		return 0, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "引擎 handle 不能为负数")
	}
	if handle == 0 {
		return s.defaultHandle, nil
	}
	return handle, nil
}

func (s *httpBridgeServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /v1/meta", s.withAuth(s.handleMeta))
	mux.HandleFunc("POST /v1/engines", s.withAuth(s.handleCreateEngine))
	mux.HandleFunc("DELETE /v1/engines/{handle}", s.withAuth(s.handleCloseEngine))
	mux.HandleFunc("POST /v1/invoke", s.withAuth(s.handleInvoke))
	mux.HandleFunc("POST /v1/cancel", s.withAuth(s.handleCancel))
	mux.HandleFunc("POST /v1/jobs", s.withAuth(s.handleStartJob))
	mux.HandleFunc("GET /v1/jobs/{jobID}/events", s.withAuth(s.handlePollEvents))
	mux.HandleFunc("GET /v1/jobs/{jobID}/stream", s.withAuth(s.handleStreamEvents))
	return mux
}

func parseBearerAuth(header string) (scheme, token string, ok bool) {
	fields := strings.Fields(header)
	if len(fields) != 2 {
		return "", "", false
	}
	return fields[0], fields[1], true
}

func (s *httpBridgeServer) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" {
			scheme, supplied, ok := parseBearerAuth(r.Header.Get("Authorization"))
			if !ok || !strings.EqualFold(scheme, "Bearer") {
				writeEnvelope(w, http.StatusUnauthorized, bridge.MarshalError(protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeUpstreamUnauthorized, "缺少有效的 Bearer 访问令牌")))
				return
			}
			if subtle.ConstantTimeCompare([]byte(supplied), []byte(s.token)) != 1 {
				writeEnvelope(w, http.StatusUnauthorized, bridge.MarshalError(protocol.Fail(protocol.FailureIdentityInvalid, protocol.CodeUpstreamUnauthorized, "访问令牌无效")))
				return
			}
		}
		next(w, r)
	}
}

func writeEnvelope(w http.ResponseWriter, status int, envJSON []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(envJSON)
}

func (s *httpBridgeServer) readLimitedBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	limit := s.maxBodyBytes
	if limit <= 0 {
		limit = maxBridgeRequestBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	defer r.Body.Close()
	return io.ReadAll(r.Body)
}

func writeReadBodyError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeEnvelope(w, http.StatusRequestEntityTooLarge, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "请求体超出单请求大小上限")))
		return
	}
	writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "读取请求体失败")))
}

func (s *httpBridgeServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeEnvelope(w, http.StatusOK, bridge.MarshalOK(map[string]any{"status": "ok"}))
}

func (s *httpBridgeServer) handleMeta(w http.ResponseWriter, r *http.Request) {
	reqCtx, cancel := s.requestContext(r)
	defer cancel()
	writeEnvelope(w, http.StatusOK, s.reg.InvokeContext(reqCtx, s.defaultHandle, "", "meta.info", nil))
}

func (s *httpBridgeServer) handleCreateEngine(w http.ResponseWriter, r *http.Request) {
	raw, err := s.readLimitedBody(w, r)
	if err != nil {
		writeReadBodyError(w, err)
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		writeEnvelope(w, http.StatusServiceUnavailable, bridge.MarshalError(protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "桥接服务已关闭")))
		return
	}
	s.mu.Unlock()

	handle, env := s.reg.CreateEngine(raw, bridge.HostHooks{})
	if handle > 0 {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = s.reg.CloseEngine(handle)
			writeEnvelope(w, http.StatusServiceUnavailable, bridge.MarshalError(protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "桥接服务已关闭")))
			return
		}
		s.handles[handle] = struct{}{}
		s.mu.Unlock()
		writeEnvelope(w, http.StatusOK, env)
		return
	}
	writeEnvelope(w, http.StatusBadRequest, env)
}

func (s *httpBridgeServer) handleCloseEngine(w http.ResponseWriter, r *http.Request) {
	handle, err := strconv.ParseInt(r.PathValue("handle"), 10, 64)
	if err != nil || handle <= 0 {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "引擎句柄格式无效")))
		return
	}
	if handle == s.defaultHandle {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "不能关闭 Sidecar 默认引擎句柄")))
		return
	}
	s.mu.Lock()
	delete(s.handles, handle)
	s.mu.Unlock()
	writeEnvelope(w, http.StatusOK, s.reg.CloseEngine(handle))
}

func (s *httpBridgeServer) handleInvoke(w http.ResponseWriter, r *http.Request) {
	raw, err := s.readLimitedBody(w, r)
	if err != nil {
		writeReadBodyError(w, err)
		return
	}
	var req struct {
		Handle int64           `json:"handle,omitempty"`
		CallID string          `json:"call_id,omitempty"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params,omitempty"`
	}
	if err := decodeStrictJSONObject(raw, &req); err != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "请求体 JSON 无效: "+err.Error())))
		return
	}
	if strings.TrimSpace(req.Method) == "" {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "请求缺少有效 method")))
		return
	}
	handle, handleErr := s.resolveHandle(req.Handle)
	if handleErr != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(handleErr))
		return
	}
	reqCtx, cancel := s.requestContext(r)
	defer cancel()
	env := s.reg.InvokeContext(reqCtx, handle, req.CallID, req.Method, req.Params)
	writeEnvelope(w, http.StatusOK, env)
}

func (s *httpBridgeServer) handleCancel(w http.ResponseWriter, r *http.Request) {
	raw, err := s.readLimitedBody(w, r)
	if err != nil {
		writeReadBodyError(w, err)
		return
	}
	var req struct {
		Handle int64  `json:"handle,omitempty"`
		ID     string `json:"id"`
	}
	if err := decodeStrictJSONObject(raw, &req); err != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "请求体 JSON 无效: "+err.Error())))
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "请求缺少取消目标 id")))
		return
	}
	handle, handleErr := s.resolveHandle(req.Handle)
	if handleErr != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(handleErr))
		return
	}
	writeEnvelope(w, http.StatusOK, s.reg.Cancel(handle, req.ID))
}

func (s *httpBridgeServer) handleStartJob(w http.ResponseWriter, r *http.Request) {
	raw, err := s.readLimitedBody(w, r)
	if err != nil {
		writeReadBodyError(w, err)
		return
	}
	var req struct {
		Handle int64           `json:"handle,omitempty"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params,omitempty"`
	}
	if err := decodeStrictJSONObject(raw, &req); err != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "请求体 JSON 无效: "+err.Error())))
		return
	}
	if strings.TrimSpace(req.Method) == "" {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "请求缺少后台任务 method")))
		return
	}
	handle, handleErr := s.resolveHandle(req.Handle)
	if handleErr != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(handleErr))
		return
	}
	writeEnvelope(w, http.StatusOK, s.reg.StartJob(handle, req.Method, req.Params))
}

func parseOptionalNonNegativeInt64(raw, name string) (int64, bool, *protocol.Error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false, nil
	}
	v, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || v < 0 {
		return 0, false, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, fmt.Sprintf("参数 %s 必须为非负整数", name))
	}
	return v, true, nil
}

func (s *httpBridgeServer) handlePollEvents(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("jobID"))
	if jobID == "" {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "缺少 jobID")))
		return
	}
	q := r.URL.Query()
	rawHandle, _, pErr := parseOptionalNonNegativeInt64(q.Get("handle"), "handle")
	if pErr != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(pErr))
		return
	}
	handle, handleErr := s.resolveHandle(rawHandle)
	if handleErr != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(handleErr))
		return
	}
	afterSeq, _, pErr := parseOptionalNonNegativeInt64(q.Get("after_seq"), "after_seq")
	if pErr != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(pErr))
		return
	}
	waitMs, _, pErr := parseOptionalNonNegativeInt64(q.Get("wait_ms"), "wait_ms")
	if pErr != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(pErr))
		return
	}
	reqCtx, cancel := s.requestContext(r)
	defer cancel()
	writeEnvelope(w, http.StatusOK, s.pollEventsFn(reqCtx, handle, jobID, afterSeq, waitMs))
}

func (s *httpBridgeServer) handleStreamEvents(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("jobID"))
	if jobID == "" {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "缺少 jobID")))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeEnvelope(w, http.StatusInternalServerError, bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeInternal, "当前连接不支持 SSE 流式推送")))
		return
	}
	q := r.URL.Query()
	rawHandle, _, pErr := parseOptionalNonNegativeInt64(q.Get("handle"), "handle")
	if pErr != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(pErr))
		return
	}
	handle, handleErr := s.resolveHandle(rawHandle)
	if handleErr != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(handleErr))
		return
	}
	afterSeq, hasAfterSeq, pErr := parseOptionalNonNegativeInt64(q.Get("after_seq"), "after_seq")
	if pErr != nil {
		writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(pErr))
		return
	}
	if !hasAfterSeq {
		if lastEventID := strings.TrimSpace(r.Header.Get("Last-Event-ID")); lastEventID != "" {
			afterSeq, _, pErr = parseOptionalNonNegativeInt64(lastEventID, "Last-Event-ID")
			if pErr != nil {
				writeEnvelope(w, http.StatusBadRequest, bridge.MarshalError(pErr))
				return
			}
		}
	}

	reqCtx, cancel := s.requestContext(r)
	defer cancel()

	// 先拉一次快速探测任务与句柄是否存在，避免先写 text/event-stream 头后再报错。
	firstRaw := s.pollEventsFn(reqCtx, handle, jobID, afterSeq, 0)
	firstPoll, protoErr := bridge.UnmarshalEnvelope[bridge.JobPollResult](firstRaw)
	if protoErr != nil {
		status := http.StatusInternalServerError
		switch protoErr.Code {
		case protocol.CodeBridgeHandleNotFound:
			status = http.StatusNotFound
		case protocol.CodeBridgeInvalidRequest:
			status = http.StatusBadRequest
		case protocol.CodeStopped:
			status = http.StatusServiceUnavailable
		}
		writeEnvelope(w, status, firstRaw)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	emitBatch := func(poll bridge.JobPollResult) bool {
		if poll.Truncated {
			truncPayload, err := json.Marshal(map[string]any{
				"job_id":     poll.JobID,
				"oldest_seq": poll.OldestSeq,
				"last_seq":   poll.LastSeq,
			})
			if err == nil {
				if _, err := fmt.Fprintf(w, "event: truncated\ndata: %s\n\n", truncPayload); err != nil {
					return false
				}
			}
		}
		for _, ev := range poll.Events {
			payload, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, payload); err != nil {
				return false
			}
			afterSeq = ev.Seq
		}
		flusher.Flush()
		return true
	}

	if !emitBatch(firstPoll) || firstPoll.Done {
		return
	}

	for {
		if reqCtx.Err() != nil {
			return
		}
		raw := s.pollEventsFn(reqCtx, handle, jobID, afterSeq, 1000)
		if reqCtx.Err() != nil {
			return
		}
		poll, err := bridge.UnmarshalEnvelope[bridge.JobPollResult](raw)
		if err != nil {
			return
		}
		if poll.Truncated || len(poll.Events) > 0 {
			if !emitBatch(poll) {
				return
			}
		} else {
			// 发送 SSE 心跳注释防止反向代理空闲断连。
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
		if poll.Done {
			return
		}
	}
}
