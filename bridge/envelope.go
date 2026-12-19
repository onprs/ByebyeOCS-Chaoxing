// Package bridge 提供语言无关的 JSON/Bytes 命令分发门面、托管异步任务事件流与宿主反向桥接。
//
// 所有跨编程体系边界（Android gomobile AAR、C-ABI 共享库、CLI stdio JSON-RPC、本地 HTTP/SSE Sidecar）
// 统一复用本包暴露的 6 个扁平原语与版本化 v1 契约，避免在各语言侧重复编写协议与状态机逻辑。
package bridge

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

// SchemaVersion 标识当前跨语言桥接协议契约版本。
const SchemaVersion = "v1"

// Envelope 是所有 bridge 调用统一返回的顶层 JSON 信封。
type Envelope struct {
	SchemaVersion string          `json:"schema_version"`
	OK            bool            `json:"ok"`
	Data          json.RawMessage `json:"data,omitempty"`
	Error         *protocol.Error `json:"error,omitempty"`
}

// MarshalOK 将成功载荷编码为标准 v1 信封 JSON。
func MarshalOK(data any) []byte {
	var raw json.RawMessage
	if data != nil {
		encoded, err := json.Marshal(data)
		if err != nil {
			return MarshalError(protocol.Fail(protocol.FailurePermanent, protocol.CodeInternal, "响应序列化失败: "+err.Error()))
		}
		raw = encoded
	}
	out, _ := json.Marshal(Envelope{
		SchemaVersion: SchemaVersion,
		OK:            true,
		Data:          raw,
	})
	return out
}

// MarshalError 将任意 Go error 规整为携带稳定机器码的标准 v1 错误信封 JSON。
func MarshalError(err error) []byte {
	protoErr := normalizeError(err)
	out, _ := json.Marshal(Envelope{
		SchemaVersion: SchemaVersion,
		OK:            false,
		Error:         protoErr,
	})
	return out
}

func normalizeError(err error) *protocol.Error {
	if err == nil {
		return protocol.Fail(protocol.FailurePermanent, protocol.CodeInternal, "未知错误")
	}
	var protoErr *protocol.Error
	if errors.As(err, &protoErr) && protoErr != nil {
		cp := *protoErr
		if cp.Code == "" {
			cp.Code = protocol.DefaultCodeForClass(cp.Class)
		}
		return &cp
	}
	if errors.Is(err, context.Canceled) {
		return protocol.Fail(protocol.FailureCancelled, protocol.CodeCancelled, "调用已取消")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return protocol.Fail(protocol.FailureTransient, protocol.CodeUpstreamTimeout, "调用超时")
	}
	return protocol.Fail(protocol.FailurePermanent, protocol.CodeInternal, err.Error())
}

// UnmarshalEnvelope 解析标准 v1 信封并反序列化成功数据；失败时返回结构化 *protocol.Error。
func UnmarshalEnvelope[T any](raw []byte) (T, *protocol.Error) {
	var zero T
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return zero, protocol.Fail(protocol.FailurePermanent, protocol.CodeBridgeInvalidRequest, "桥接响应信封格式无效")
	}
	if !env.OK {
		if env.Error != nil {
			return zero, env.Error
		}
		return zero, protocol.Fail(protocol.FailurePermanent, protocol.CodeInternal, "桥接调用失败")
	}
	if len(env.Data) == 0 {
		return zero, nil
	}
	var value T
	if err := json.Unmarshal(env.Data, &value); err != nil {
		return zero, protocol.Fail(protocol.FailurePermanent, protocol.CodeInternal, "桥接响应数据解析失败: "+err.Error())
	}
	return value, nil
}
