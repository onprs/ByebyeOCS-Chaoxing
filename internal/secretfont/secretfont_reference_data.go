package secretfont

import (
	"errors"
	"os"
	"sync"

	"golang.org/x/image/font/sfnt"
	"golang.org/x/sync/singleflight"
)

// ErrReferenceMissing 表示解码需要 SFR2 原版字形参考库但当前尚未加载。
var ErrReferenceMissing = errors.New("字形参考库未加载")

// Reference 封装解析后的 SFR2 原版字体轮廓参考库，支持按需加载与实例级释放。
type Reference struct {
	inner *secretFontReference
}

// LoadReference 从 SFR2 gzip 压缩字节流加载字形参考库。
func LoadReference(gzData []byte) (*Reference, error) {
	parsed, err := parseSecretFontReference(gzData)
	if err != nil {
		return nil, err
	}
	return &Reference{inner: parsed}, nil
}

// LoadReferenceFile 从指定文件路径加载 SFR2 gzip 字形参考库。
func LoadReferenceFile(path string) (*Reference, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return LoadReference(data)
}

// EntryCount 返回参考库包含的字形映射条目数。
func (r *Reference) EntryCount() int {
	if r == nil || r.inner == nil {
		return 0
	}
	return len(r.inner.entries)
}

// ByteSize 返回解压后参考载荷占用的字节数。
func (r *Reference) ByteSize() int {
	if r == nil || r.inner == nil {
		return 0
	}
	return len(r.inner.data)
}

// ClearCache 清空该参考库运行期积累的轮廓匹配结果缓存。
func (r *Reference) ClearCache() {
	if r == nil || r.inner == nil {
		return
	}
	r.inner.cache.mu.Lock()
	r.inner.cache.values = nil
	r.inner.cache.keys = nil
	r.inner.cache.next = 0
	r.inner.cache.mu.Unlock()
}

var (
	defaultRefMu    sync.RWMutex
	defaultRefTable *secretFontReference
)

// HasEmbeddedReference 返回当前构建产物是否内置了 SFR2 参考库。
func HasEmbeddedReference() bool {
	return len(secretReferenceData) > 0
}

// DefaultReferenceLoaded 返回当前进程内默认参考库是否已加载到内存。
func DefaultReferenceLoaded() bool {
	defaultRefMu.RLock()
	loaded := defaultRefTable != nil
	defaultRefMu.RUnlock()
	return loaded
}

// CurrentStatus 在单次读锁内原子采集内置与默认参考库状态，绝不触发延迟解析。
func CurrentStatus() (embedded, defaultLoaded bool, entryCount, byteSize int) {
	embedded = len(secretReferenceData) > 0
	defaultRefMu.RLock()
	table := defaultRefTable
	if table != nil {
		defaultLoaded = true
		entryCount = len(table.entries)
		byteSize = len(table.data)
	}
	defaultRefMu.RUnlock()
	return embedded, defaultLoaded, entryCount, byteSize
}

// SetDefaultReference 设置进程级默认参考库；传入 nil 等价于释放默认缓存。
func SetDefaultReference(ref *Reference) {
	defaultRefMu.Lock()
	if ref == nil {
		defaultRefTable = nil
	} else {
		defaultRefTable = ref.inner
	}
	defaultRefMu.Unlock()
}

// ReleaseDefaultReference 释放进程级默认参考库引用以便 GC 回收内存（适合移动端 onTrimMemory）。
func ReleaseDefaultReference() {
	defaultRefMu.Lock()
	defaultRefTable = nil
	defaultRefMu.Unlock()
}

// DefaultReference 获取当前默认参考库；若启用内置数据且尚未加载，则按需解析一次。
func DefaultReference() (*Reference, error) {
	table := secretReference()
	if table == nil {
		return nil, ErrReferenceMissing
	}
	return &Reference{inner: table}, nil
}

func secretReference() *secretFontReference {
	defaultRefMu.RLock()
	table := defaultRefTable
	defaultRefMu.RUnlock()
	if table != nil {
		return table
	}
	if len(secretReferenceData) == 0 {
		return nil
	}
	defaultRefMu.Lock()
	defer defaultRefMu.Unlock()
	if defaultRefTable != nil {
		return defaultRefTable
	}
	parsed, err := parseSecretFontReference(secretReferenceData)
	if err != nil {
		return nil
	}
	defaultRefTable = parsed
	return defaultRefTable
}

const maxSecretReferenceCache = 4096

type secretReferenceCache struct {
	mu     sync.Mutex
	values map[string]secretReferenceMatch
	keys   []string
	next   int
	group  singleflight.Group
}

func (t *secretFontReference) matchCached(font *sfnt.Font, gid uint16, signature string) secretReferenceMatch {
	if font == nil {
		return secretReferenceMatch{}
	}
	cache := &t.cache
	cache.mu.Lock()
	cached, ok := cache.values[signature]
	cache.mu.Unlock()
	if ok {
		return cached
	}
	value, _, _ := cache.group.Do(signature, func() (any, error) {
		cache.mu.Lock()
		cached, ok := cache.values[signature]
		cache.mu.Unlock()
		if ok {
			return cached, nil
		}
		matched := t.match(font, gid)
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cache.values == nil {
			cache.values = make(map[string]secretReferenceMatch)
		}
		if len(cache.keys) < maxSecretReferenceCache {
			cache.keys = append(cache.keys, signature)
		} else {
			delete(cache.values, cache.keys[cache.next])
			cache.keys[cache.next] = signature
			cache.next = (cache.next + 1) % maxSecretReferenceCache
		}
		cache.values[signature] = matched
		return matched, nil
	})
	return value.(secretReferenceMatch)
}
