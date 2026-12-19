package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

// HostTransport 允许 Android OkHttp、Python httpx、Node undici 等宿主网络栈接管底层单跳 HTTP 传输。
// reqJSON 为 protocol.HTTPRequest 的 UTF-8 JSON，返回值须为 protocol.HTTPResponse 的 UTF-8 JSON。
type HostTransport interface {
	DoJSON(reqJSON []byte) ([]byte, error)
}

// HostCache 允许外部宿主（如 Android Room/DataStore、SQLite、Redis）接管章节卡片页码缓存持久化。
// entryJSON 为 protocol.ResourceCacheEntry 的 UTF-8 JSON；未命中时 LoadCardIndexesJSON 返回空切片与 nil 错误。
type HostCache interface {
	LoadCardIndexesJSON(key string) ([]byte, error)
	StoreCardIndexesJSON(key string, entryJSON []byte) error
}

// EventSink 接收托管异步任务产生的 JSON 编码 JobEvent 实时推送。
type EventSink interface {
	OnEvent(eventJSON []byte)
}

// HostHooks 聚合宿主语言可按需注入的底层扩展钩子。
type HostHooks struct {
	Transport   HostTransport
	Cache       HostCache
	EventSink   EventSink
	GoTransport protocol.HTTPTransport
	GoCache     protocol.CourseResourceCache
	Now         func() time.Time
	Wait        func(context.Context, time.Duration) error
}

type hostTransportAdapter struct {
	host HostTransport
}

func (a hostTransportAdapter) Do(ctx context.Context, req protocol.HTTPRequest) (protocol.HTTPResponse, error) {
	if err := ctx.Err(); err != nil {
		return protocol.HTTPResponse{}, err
	}
	rawReq, err := json.Marshal(req)
	if err != nil {
		return protocol.HTTPResponse{}, err
	}
	rawResp, err := a.host.DoJSON(rawReq)
	if err != nil {
		return protocol.HTTPResponse{}, err
	}
	if err := ctx.Err(); err != nil {
		return protocol.HTTPResponse{}, err
	}
	if len(rawResp) == 0 {
		return protocol.HTTPResponse{}, errors.New("宿主传输层返回空响应")
	}
	maxBody := req.MaxResponseBytes
	if maxBody <= 0 || maxBody > protocol.MaxWorkAudioBytes {
		maxBody = protocol.MaxWorkAudioBytes
	}
	// JSON 载荷中 body 为 Base64 编码（膨胀 4/3 倍），额外预留 256KiB 响应头与字段开销。
	maxRawJSON := (maxBody*4)/3 + 256*1024 + 4096
	if int64(len(rawResp)) > maxRawJSON {
		return protocol.HTTPResponse{}, protocol.Fail(protocol.FailureCapabilityMissing, protocol.CodeUpstreamResponseLimit, "宿主传输层响应超出允许体积")
	}
	var resp protocol.HTTPResponse
	if err := json.Unmarshal(rawResp, &resp); err != nil {
		return protocol.HTTPResponse{}, err
	}
	return resp, nil
}

type hostCacheAdapter struct {
	host HostCache
}

func (a hostCacheAdapter) LoadCardIndexes(ctx context.Context, key string) ([]int, time.Time, bool) {
	if ctx.Err() != nil {
		return nil, time.Time{}, false
	}
	raw, err := a.host.LoadCardIndexesJSON(key)
	if err != nil || len(raw) == 0 {
		return nil, time.Time{}, false
	}
	var entry protocol.ResourceCacheEntry
	if json.Unmarshal(raw, &entry) != nil {
		return nil, time.Time{}, false
	}
	return entry.Indexes, entry.ExpiresAt, true
}

func (a hostCacheAdapter) StoreCardIndexes(ctx context.Context, key string, indexes []int, expires time.Time) {
	if ctx.Err() != nil {
		return
	}
	raw, err := json.Marshal(protocol.ResourceCacheEntry{
		Key:       key,
		Indexes:   indexes,
		ExpiresAt: expires.UTC(),
	})
	if err != nil {
		return
	}
	_ = a.host.StoreCardIndexesJSON(key, raw)
}
