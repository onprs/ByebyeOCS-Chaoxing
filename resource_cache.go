package chaoxing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

const (
	resourceCacheTTL   = 24 * time.Hour
	resourceCacheLimit = 4096
)

type cardLayout struct {
	indexes []int
	expires time.Time
	usedAt  time.Time
}

type resourceCache struct {
	mu      sync.Mutex
	entries map[string]cardLayout
	flights map[string]chan struct{}
	store   protocol.CourseResourceCache
	hits    uint64
	misses  uint64
}

// SetResourceCache 挂载外部卡片页码缓存存储；传 nil 时退回仅使用进程内缓存。
func (c *Client) SetResourceCache(store protocol.CourseResourceCache) {
	c.resourceCache.mu.Lock()
	c.resourceCache.store = store
	c.resourceCache.mu.Unlock()
}

// ResourceCacheStats 返回脱敏的卡片目录缓存命中统计。
func (c *Client) ResourceCacheStats() protocol.ResourceCacheStats {
	c.resourceCache.mu.Lock()
	defer c.resourceCache.mu.Unlock()
	return protocol.ResourceCacheStats{Hits: c.resourceCache.hits, Misses: c.resourceCache.misses}
}

// ExportResourceCache 导出当前有效的进程内卡片目录缓存快照，便于跨语言持久化至 SQLite/Room/Redis。
func (c *Client) ExportResourceCache() []protocol.ResourceCacheEntry {
	now := c.now()
	c.resourceCache.mu.Lock()
	defer c.resourceCache.mu.Unlock()
	result := make([]protocol.ResourceCacheEntry, 0, len(c.resourceCache.entries))
	for key, entry := range c.resourceCache.entries {
		if !entry.expires.After(now) {
			continue
		}
		result = append(result, protocol.ResourceCacheEntry{
			Key:       key,
			Indexes:   append([]int(nil), entry.indexes...),
			ExpiresAt: entry.expires.UTC(),
		})
	}
	return result
}

// ImportResourceCache 导入外部持久化的卡片目录缓存快照，自动过滤过期或非法条目，返回成功导入条数。
func (c *Client) ImportResourceCache(entries []protocol.ResourceCacheEntry) int {
	now := c.now()
	maxExpiry := now.Add(resourceCacheTTL)
	c.resourceCache.mu.Lock()
	defer c.resourceCache.mu.Unlock()
	if c.resourceCache.entries == nil {
		c.resourceCache.entries = map[string]cardLayout{}
		c.resourceCache.flights = map[string]chan struct{}{}
	}
	imported := 0
	for _, item := range entries {
		if strings.TrimSpace(item.Key) == "" || !validCardIndexes(item.Indexes) || !item.ExpiresAt.After(now) {
			continue
		}
		expires := item.ExpiresAt
		if expires.After(maxExpiry) {
			expires = maxExpiry
		}
		if len(c.resourceCache.entries) >= resourceCacheLimit {
			evictOldestCacheEntry(c.resourceCache.entries, now)
		}
		c.resourceCache.entries[item.Key] = cardLayout{
			indexes: append([]int(nil), item.Indexes...),
			expires: expires,
			usedAt:  now,
		}
		imported++
	}
	return imported
}

func (c *Client) resourceKey(course protocol.CourseRef, chapterID string) string {
	raw := strings.Join([]string{
		protocol.AdapterVersion,
		"card-layout-v1",
		c.endpoints.Study,
		c.endpoints.Cards,
		course.CourseID,
		course.ClassID,
		course.CycleKey,
		chapterID,
	}, "\x00")
	digest := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(digest[:])
}

func validCardIndexes(indexes []int) bool {
	if len(indexes) == 0 || len(indexes) > protocol.MaxChapterCards {
		return false
	}
	previous := -1
	for _, index := range indexes {
		if index <= previous || index < 0 || index >= protocol.MaxChapterCards {
			return false
		}
		previous = index
	}
	return true
}

func evictOldestCacheEntry(entries map[string]cardLayout, now time.Time) {
	oldestKey := ""
	var oldest time.Time
	for candidate, entry := range entries {
		if !entry.expires.After(now) {
			oldestKey = candidate
			break
		}
		if oldestKey == "" || entry.usedAt.Before(oldest) {
			oldestKey, oldest = candidate, entry.usedAt
		}
	}
	if oldestKey != "" {
		delete(entries, oldestKey)
	}
}

func (c *Client) cachedCardIndexes(ctx context.Context, key string, load func() ([]int, error)) ([]int, error) {
	cache := &c.resourceCache
	for {
		now := c.now()
		cache.mu.Lock()
		if cache.entries == nil {
			cache.entries = map[string]cardLayout{}
			cache.flights = map[string]chan struct{}{}
		}
		if entry, ok := cache.entries[key]; ok && now.Before(entry.expires) {
			entry.usedAt = now
			cache.entries[key] = entry
			cache.hits++
			cache.mu.Unlock()
			return append([]int(nil), entry.indexes...), nil
		}
		if pending, ok := cache.flights[key]; ok {
			cache.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-pending:
				continue
			}
		}
		pending := make(chan struct{})
		cache.flights[key] = pending
		store := cache.store
		cache.mu.Unlock()

		indexes, expires, hit := []int(nil), time.Time{}, false
		if store != nil {
			indexes, expires, hit = store.LoadCardIndexes(ctx, key)
			hit = hit && validCardIndexes(indexes) && expires.After(now) && !expires.After(now.Add(resourceCacheTTL))
		}
		var err error
		if !hit {
			indexes, err = load()
			expires = c.now().Add(resourceCacheTTL)
			if err == nil && validCardIndexes(indexes) && store != nil {
				store.StoreCardIndexes(ctx, key, indexes, expires)
			}
		}
		cache.mu.Lock()
		if hit {
			cache.hits++
		} else {
			cache.misses++
		}
		if err == nil && validCardIndexes(indexes) {
			if len(cache.entries) >= resourceCacheLimit {
				evictOldestCacheEntry(cache.entries, now)
			}
			cache.entries[key] = cardLayout{
				indexes: append([]int(nil), indexes...),
				expires: expires,
				usedAt:  now,
			}
		}
		delete(cache.flights, key)
		close(pending)
		cache.mu.Unlock()
		return indexes, err
	}
}

func (c *Client) reloadCardIndexes(ctx context.Context, key string, load func() ([]int, error)) ([]int, error) {
	indexes, err := load()
	expires := c.now().Add(resourceCacheTTL)
	cache := &c.resourceCache
	cache.mu.Lock()
	store := cache.store
	if err == nil && validCardIndexes(indexes) {
		now := c.now()
		if cache.entries == nil {
			cache.entries = map[string]cardLayout{}
		}
		if _, exists := cache.entries[key]; !exists && len(cache.entries) >= resourceCacheLimit {
			evictOldestCacheEntry(cache.entries, now)
		}
		cache.entries[key] = cardLayout{
			indexes: append([]int(nil), indexes...),
			expires: expires,
			usedAt:  now,
		}
		cache.misses++
	}
	cache.mu.Unlock()
	if store != nil && err == nil && validCardIndexes(indexes) {
		store.StoreCardIndexes(ctx, key, indexes, expires)
	}
	return indexes, err
}

// seedCardIndexes 将经平台指纹校验有效的章节卡片页码回填至缓存，不覆盖尚未过期的现有条目。
func (c *Client) seedCardIndexes(ctx context.Context, key string, indexes []int) {
	if strings.TrimSpace(key) == "" || !validCardIndexes(indexes) {
		return
	}
	now := c.now()
	expires := now.Add(resourceCacheTTL)
	cache := &c.resourceCache
	cache.mu.Lock()
	if cache.entries == nil {
		cache.entries = map[string]cardLayout{}
		cache.flights = map[string]chan struct{}{}
	}
	if existing, ok := cache.entries[key]; ok && now.Before(existing.expires) {
		cache.mu.Unlock()
		return
	}
	if len(cache.entries) >= resourceCacheLimit {
		evictOldestCacheEntry(cache.entries, now)
	}
	copied := append([]int(nil), indexes...)
	cache.entries[key] = cardLayout{
		indexes: copied,
		expires: expires,
		usedAt:  now,
	}
	store := cache.store
	cache.mu.Unlock()
	if store != nil {
		store.StoreCardIndexes(ctx, key, copied, expires)
	}
}
