package localcache

import (
	"container/list"
	"math"
	"os"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"sync"
	"time"
)

type entry[T any] struct {
	value        T
	expiresAt    time.Time
	refreshAfter time.Time
	// element is the key's place in the insertion order, so deleting an entry also drops it from the order.
	element *list.Element
}

type LocalCache[T any] struct {
	mu     sync.RWMutex
	values map[string]entry[T]
	// order holds keys oldest first; a full cache evicts from the front.
	order      *list.List
	refreshing map[string]struct{}
	maxEntries int
	// lastPressurePrune spaces out halving the cache under memory pressure.
	lastPressurePrune time.Time
}

// pressurePruneInterval keeps memory pressure from halving the cache on every insert.
const pressurePruneInterval = 5 * time.Second

func NewLocalCache[T any](maxEntries ...int) *LocalCache[T] {
	max := 1024
	if len(maxEntries) > 0 && maxEntries[0] > 0 {
		max = maxEntries[0]
	}
	return &LocalCache[T]{
		values:     make(map[string]entry[T]),
		order:      list.New(),
		refreshing: make(map[string]struct{}),
		maxEntries: max,
	}
}

func (c *LocalCache[T]) Get(key string) (T, bool, bool) {
	now := time.Now()

	c.mu.RLock()
	item, ok := c.values[key]
	c.mu.RUnlock()

	var zero T
	if !ok {
		return zero, false, false
	}
	if now.After(item.expiresAt) {
		c.mu.Lock()
		if latest, exists := c.values[key]; exists && now.After(latest.expiresAt) {
			c.deleteLocked(key, latest)
		}
		c.mu.Unlock()
		return zero, false, false
	}

	return item.value, true, now.After(item.refreshAfter)
}

func (c *LocalCache[T]) Set(key string, value T, ttl time.Duration, refreshAfter time.Duration) {
	now := time.Now()
	if refreshAfter <= 0 || refreshAfter > ttl {
		refreshAfter = ttl
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	existing, exists := c.values[key]
	if !exists && now.Sub(c.lastPressurePrune) > pressurePruneInterval && memoryPressure() {
		c.lastPressurePrune = now
		c.dropExpiredLocked(now)
		c.pruneToLocked(c.maxEntries / 2)
	}
	if !exists && c.maxEntries > 0 && len(c.values) >= c.maxEntries {
		c.pruneToLocked(c.maxEntries - 1)
	}

	element := existing.element
	if !exists {
		element = c.order.PushBack(key)
	}
	c.values[key] = entry[T]{
		value:        value,
		expiresAt:    now.Add(ttl),
		refreshAfter: now.Add(refreshAfter),
		element:      element,
	}
}

func (c *LocalCache[T]) StartRefresh(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.refreshing[key]; ok {
		return false
	}
	c.refreshing[key] = struct{}{}
	return true
}

func (c *LocalCache[T]) FinishRefresh(key string) {
	c.mu.Lock()
	delete(c.refreshing, key)
	c.mu.Unlock()
}

func (c *LocalCache[T]) deleteLocked(key string, item entry[T]) {
	delete(c.values, key)
	if item.element != nil {
		c.order.Remove(item.element)
	}
}

func (c *LocalCache[T]) dropExpiredLocked(now time.Time) {
	for key, item := range c.values {
		if now.After(item.expiresAt) {
			c.deleteLocked(key, item)
		}
	}
}

// SweepExpiredEvery drops expired entries on a timer. Without it an expired entry stays in memory until its key
// is read again or the cache fills up, which for large values (parsed profiles) holds memory for good.
func (c *LocalCache[T]) SweepExpiredEvery(interval time.Duration) {
	go func() {
		for range time.Tick(interval) {
			c.mu.Lock()
			c.dropExpiredLocked(time.Now())
			c.mu.Unlock()
		}
	}()
}

// pruneToLocked evicts the oldest entries until at most target remain.
func (c *LocalCache[T]) pruneToLocked(target int) {
	if target < 0 {
		target = 0
	}
	for len(c.values) > target {
		oldest := c.order.Front()
		if oldest == nil {
			return
		}
		key := oldest.Value.(string)
		c.deleteLocked(key, c.values[key])
	}
}

func memoryPressure() bool {
	limitMB := localCacheHeapLimitMB()
	if limitMB <= 0 {
		return false
	}
	// What the last collection found in use. The size of the heap also counts garbage waiting to be collected, which
	// at a high GOGC is most of it, and would halve the caches when nothing is short of memory.
	// runtime/metrics reads this without the stop-the-world pause of runtime.ReadMemStats, which ran on every Set.
	sample := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(sample)
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return false
	}
	return sample[0].Value.Uint64() > uint64(limitMB)*1024*1024
}

var (
	heapLimitOnce sync.Once
	heapLimitMB   int
)

// localCacheHeapLimitMB is LOCAL_CACHE_HEAP_LIMIT_MB, or half of the process's memory limit (see configureMemoryLimit
// in main.go), or 512 without one.
func localCacheHeapLimitMB() int {
	heapLimitOnce.Do(func() {
		heapLimitMB = 512
		if limit := debug.SetMemoryLimit(-1); limit < math.MaxInt64 {
			heapLimitMB = int(limit >> 21)
		}
		if raw := os.Getenv("LOCAL_CACHE_HEAP_LIMIT_MB"); raw != "" {
			if value, err := strconv.Atoi(raw); err == nil {
				heapLimitMB = value
			}
		}
	})
	return heapLimitMB
}
