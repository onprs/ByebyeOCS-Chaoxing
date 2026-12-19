package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/onprs/ByebyeOCS-Chaoxing/bridge"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type jsonRPCNotification struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type stdioEventSink struct {
	srv    *stdioServer
	handle atomic.Int64
}

func (s *stdioEventSink) OnEvent(eventJSON []byte) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(eventJSON, &payload); err == nil && payload != nil {
		if h := s.handle.Load(); h > 0 {
			payload["handle"] = json.RawMessage(strconv.FormatInt(h, 10))
		}
		if merged, err := json.Marshal(payload); err == nil {
			_ = s.srv.writeJSON(jsonRPCNotification{
				JSONRPC: "2.0",
				Method:  "bridge.event",
				Params:  json.RawMessage(merged),
			})
			return
		}
	}
	_ = s.srv.writeJSON(jsonRPCNotification{
		JSONRPC: "2.0",
		Method:  "bridge.event",
		Params:  json.RawMessage(bytes.Clone(eventJSON)),
	})
}

type stdioServer struct {
	reg           *bridge.Registry
	defaultHandle int64
	maxLineBytes  int

	mu       sync.Mutex
	closed   bool
	handles  map[int64]struct{}
	stdin    io.Reader
	stdout   io.Writer
	stderr   io.Writer
	writeMu  sync.Mutex
	wg       sync.WaitGroup
	closeOne sync.Once
}

func newStdioServer(defaultConfigJSON []byte, stdin io.Reader, stdout, stderr io.Writer) (*stdioServer, error) {
	reg := bridge.NewRegistry()
	srv := &stdioServer{
		reg:          reg,
		maxLineBytes: maxBridgeRequestBytes,
		handles:      map[int64]struct{}{},
		stdin:        stdin,
		stdout:       stdout,
		stderr:       stderr,
	}
	sink := &stdioEventSink{srv: srv}
	handle, envRaw := reg.CreateEngine(defaultConfigJSON, bridge.HostHooks{
		EventSink: sink,
	})
	if handle <= 0 {
		_, protoErr := bridge.UnmarshalEnvelope[any](envRaw)
		if protoErr != nil {
			return nil, protoErr
		}
		return nil, errors.New("创建默认桥接引擎失败")
	}
	sink.handle.Store(handle)
	srv.defaultHandle = handle
	srv.handles[handle] = struct{}{}
	return srv, nil
}

func (s *stdioServer) Close() {
	s.closeOne.Do(func() {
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
		s.wg.Wait()
	})
}

func (s *stdioServer) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	s.writeMu.Lock()
	_, err = s.stdout.Write(raw)
	s.writeMu.Unlock()
	return err
}

// readBoundedLine 按单行上限读取输入，超限时丢弃该行剩余字节直至换行符，不终止后续读取。
func readBoundedLine(r *bufio.Reader, limit int) (line []byte, tooLong bool, err error) {
	var buf []byte
	for {
		frag, readErr := r.ReadSlice('\n')
		if !tooLong {
			chunk := frag
			if readErr == nil && len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
				chunk = chunk[:len(chunk)-1]
				if len(chunk) > 0 && chunk[len(chunk)-1] == '\r' {
					chunk = chunk[:len(chunk)-1]
				}
			}
			if len(buf)+len(chunk) > limit {
				tooLong = true
				buf = nil
			} else {
				buf = append(buf, chunk...)
			}
		}
		if readErr == nil {
			if !tooLong && len(buf) > 0 && buf[len(buf)-1] == '\r' {
				buf = buf[:len(buf)-1]
			}
			return buf, tooLong, nil
		}
		if errors.Is(readErr, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			if tooLong {
				return nil, true, nil
			}
			if len(buf) > 0 {
				if buf[len(buf)-1] == '\r' {
					buf = buf[:len(buf)-1]
				}
				return buf, false, nil
			}
			return nil, false, io.EOF
		}
		return nil, false, readErr
	}
}

func isValidJSONRPCID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return true
	}
	switch trimmed[0] {
	case '"':
		var s string
		return json.Unmarshal(trimmed, &s) == nil
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		var n json.Number
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&n); err != nil {
			return false
		}
		var trailing any
		return dec.Decode(&trailing) == io.EOF
	default:
		return false
	}
}

func parseJSONRPCRequest(trimmed []byte) (req jsonRPCRequest, hasID bool, rpcErr *jsonRPCError, errID json.RawMessage) {
	errID = json.RawMessage("null")
	if !json.Valid(trimmed) {
		return jsonRPCRequest{}, false, &jsonRPCError{Code: -32700, Message: "JSON 解析错误"}, errID
	}
	if trimmed[0] != '{' {
		return jsonRPCRequest{}, false, &jsonRPCError{Code: -32600, Message: "JSON-RPC 请求必须为对象"}, errID
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return jsonRPCRequest{}, false, &jsonRPCError{Code: -32700, Message: "JSON 解析错误: " + err.Error()}, errID
	}

	idInvalid := false
	if rawID, ok := fields["id"]; ok {
		hasID = true
		if isValidJSONRPCID(rawID) {
			req.ID = bytes.Clone(bytes.TrimSpace(rawID))
			errID = req.ID
		} else {
			idInvalid = true
		}
	}

	for key := range fields {
		switch key {
		case "jsonrpc", "id", "method", "params":
		default:
			return jsonRPCRequest{}, hasID, &jsonRPCError{Code: -32600, Message: "JSON-RPC 请求包含未知字段: " + key}, errID
		}
	}

	if idInvalid {
		return jsonRPCRequest{}, true, &jsonRPCError{Code: -32600, Message: "JSON-RPC id 必须为字符串、数字或 null"}, json.RawMessage("null")
	}

	rawVer, ok := fields["jsonrpc"]
	if !ok {
		return jsonRPCRequest{}, hasID, &jsonRPCError{Code: -32600, Message: "缺少 jsonrpc 字段"}, errID
	}
	if err := json.Unmarshal(rawVer, &req.JSONRPC); err != nil || req.JSONRPC != "2.0" {
		return jsonRPCRequest{}, hasID, &jsonRPCError{Code: -32600, Message: `jsonrpc 字段必须为 "2.0"`}, errID
	}

	rawMethod, ok := fields["method"]
	if !ok {
		return jsonRPCRequest{}, hasID, &jsonRPCError{Code: -32600, Message: "缺少 method 字段"}, errID
	}
	if err := json.Unmarshal(rawMethod, &req.Method); err != nil || strings.TrimSpace(req.Method) == "" {
		return jsonRPCRequest{}, hasID, &jsonRPCError{Code: -32600, Message: "method 必须为非空字符串"}, errID
	}

	if rawParams, ok := fields["params"]; ok {
		req.Params = bytes.Clone(bytes.TrimSpace(rawParams))
	}
	return req, hasID, nil, nil
}

func (s *stdioServer) Serve(ctx context.Context) error {
	type lineItem struct {
		line    []byte
		tooLong bool
		err     error
		eof     bool
	}
	lines := make(chan lineItem, 16)
	go func() {
		defer close(lines)
		send := func(item lineItem) bool {
			select {
			case lines <- item:
				return true
			case <-ctx.Done():
				return false
			}
		}
		reader := bufio.NewReaderSize(s.stdin, 64*1024)
		limit := s.maxLineBytes
		if limit <= 0 {
			limit = maxBridgeRequestBytes
		}
		for {
			line, tooLong, err := readBoundedLine(reader, limit)
			if errors.Is(err, io.EOF) {
				_ = send(lineItem{eof: true})
				return
			}
			if err != nil {
				_ = send(lineItem{err: err})
				return
			}
			if tooLong {
				if !send(lineItem{tooLong: true}) {
					return
				}
				continue
			}
			if !send(lineItem{line: line}) {
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			s.Close()
			return nil
		case item, ok := <-lines:
			if !ok || item.eof {
				s.wg.Wait()
				s.Close()
				return nil
			}
			if item.err != nil {
				s.Close()
				return item.err
			}
			if item.tooLong {
				_ = s.writeJSON(jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &jsonRPCError{Code: -32600, Message: "单行请求超出允许上限"},
				})
				continue
			}
			trimmed := bytes.TrimSpace(item.line)
			if len(trimmed) == 0 {
				continue
			}
			req, hasID, rpcErr, errID := parseJSONRPCRequest(trimmed)
			if rpcErr != nil {
				_ = s.writeJSON(jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      errID,
					Error:   rpcErr,
				})
				continue
			}
			s.wg.Add(1)
			go func(r jsonRPCRequest, sendReply bool) {
				defer s.wg.Done()
				s.handleRequest(ctx, r, sendReply)
			}(req, hasID)
		}
	}
}

func (s *stdioServer) resolveHandle(handle int64) (int64, *protocol.Error) {
	if handle < 0 {
		return 0, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "引擎 handle 不能为负数")
	}
	if handle == 0 {
		return s.defaultHandle, nil
	}
	return handle, nil
}

func rpcIDToCallID(id json.RawMessage) string {
	trimmed := strings.TrimSpace(string(id))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var str string
	if json.Unmarshal(id, &str) == nil {
		return str
	}
	return trimmed
}

func (s *stdioServer) handleRequest(ctx context.Context, req jsonRPCRequest, sendReply bool) {
	var envRaw []byte

	switch req.Method {
	case "bridge.engine.create":
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			envRaw = bridge.MarshalError(protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "桥接服务已关闭"))
			break
		}
		sink := &stdioEventSink{srv: s}
		handle, raw := s.reg.CreateEngine(req.Params, bridge.HostHooks{
			EventSink: sink,
		})
		if handle > 0 {
			sink.handle.Store(handle)
			s.mu.Lock()
			if s.closed {
				s.mu.Unlock()
				_ = s.reg.CloseEngine(handle)
				envRaw = bridge.MarshalError(protocol.Fail(protocol.FailureStopped, protocol.CodeStopped, "桥接服务已关闭"))
				break
			}
			s.handles[handle] = struct{}{}
			s.mu.Unlock()
		}
		envRaw = raw

	case "bridge.engine.close":
		var params struct {
			Handle int64 `json:"handle"`
		}
		if err := decodeStrictJSONObject(req.Params, &params); err != nil || params.Handle <= 0 {
			envRaw = bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "需要提供有效的引擎 handle"))
		} else if params.Handle == s.defaultHandle {
			envRaw = bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "不能关闭 stdio 默认引擎句柄"))
		} else {
			s.mu.Lock()
			delete(s.handles, params.Handle)
			s.mu.Unlock()
			envRaw = s.reg.CloseEngine(params.Handle)
		}

	case "bridge.invoke":
		var params struct {
			Handle int64           `json:"handle,omitempty"`
			CallID string          `json:"call_id,omitempty"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params,omitempty"`
		}
		if err := decodeStrictJSONObject(req.Params, &params); err != nil || strings.TrimSpace(params.Method) == "" {
			envRaw = bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "bridge.invoke 参数无效"))
		} else if handle, handleErr := s.resolveHandle(params.Handle); handleErr != nil {
			envRaw = bridge.MarshalError(handleErr)
		} else {
			callID := params.CallID
			if callID == "" {
				callID = rpcIDToCallID(req.ID)
			}
			envRaw = s.reg.InvokeContext(ctx, handle, callID, params.Method, params.Params)
		}

	case "bridge.cancel":
		var params struct {
			Handle int64  `json:"handle,omitempty"`
			ID     string `json:"id"`
		}
		if err := decodeStrictJSONObject(req.Params, &params); err != nil || strings.TrimSpace(params.ID) == "" {
			envRaw = bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "bridge.cancel 缺少 id 参数"))
		} else if handle, handleErr := s.resolveHandle(params.Handle); handleErr != nil {
			envRaw = bridge.MarshalError(handleErr)
		} else {
			envRaw = s.reg.Cancel(handle, params.ID)
		}

	case "bridge.job.start":
		var params struct {
			Handle int64           `json:"handle,omitempty"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params,omitempty"`
		}
		if err := decodeStrictJSONObject(req.Params, &params); err != nil || strings.TrimSpace(params.Method) == "" {
			envRaw = bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "bridge.job.start 参数无效"))
		} else if handle, handleErr := s.resolveHandle(params.Handle); handleErr != nil {
			envRaw = bridge.MarshalError(handleErr)
		} else {
			envRaw = s.reg.StartJob(handle, params.Method, params.Params)
		}

	case "bridge.job.poll":
		var params struct {
			Handle   int64  `json:"handle,omitempty"`
			JobID    string `json:"job_id"`
			AfterSeq int64  `json:"after_seq,omitempty"`
			WaitMs   int64  `json:"wait_ms,omitempty"`
		}
		if err := decodeStrictJSONObject(req.Params, &params); err != nil || strings.TrimSpace(params.JobID) == "" {
			envRaw = bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "bridge.job.poll 参数无效或缺少 job_id"))
		} else if params.AfterSeq < 0 || params.WaitMs < 0 {
			envRaw = bridge.MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "bridge.job.poll 的 after_seq 与 wait_ms 不能为负数"))
		} else if handle, handleErr := s.resolveHandle(params.Handle); handleErr != nil {
			envRaw = bridge.MarshalError(handleErr)
		} else {
			envRaw = s.reg.PollEventsContext(ctx, handle, params.JobID, params.AfterSeq, params.WaitMs)
		}

	default:
		// 允许直接以 bridge 方法名作为 JSON-RPC method（例如 method: "course.list"），降低客户端封装复杂度。
		envRaw = s.reg.InvokeContext(ctx, s.defaultHandle, rpcIDToCallID(req.ID), req.Method, req.Params)
	}

	if !sendReply {
		return
	}
	if err := s.writeJSON(jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result:  json.RawMessage(envRaw),
	}); err != nil && s.stderr != nil {
		_, _ = fmt.Fprintf(s.stderr, "写回 JSON-RPC 响应失败: %v\n", err)
	}
}
