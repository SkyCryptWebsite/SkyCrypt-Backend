package db

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"skycrypt/src/telemetry"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/klauspost/compress/zstd"
	"github.com/redis/go-redis/v9"
)

var ctx = context.Background()
var redisClient *redis.Client
var clientMutex sync.RWMutex

// Values at least this big are stored zstd-compressed; small identity keys aren't worth the frame overhead.
const compressMinBytes = 1024

// Requests on every core compress and decompress, so there is one encoder and one decoder per core, up to 8, and two at
// least for the ingest workers. A 1 MB window still finds most repeats in a profile, and an encoder and decoder
// together hold a few MB instead of about 22 MB.
var codecConcurrency = min(max(2, runtime.GOMAXPROCS(0)), 8)

// The fastest level: the large values are Hypixel bodies, which are mostly base64 of gzipped NBT and barely
// compress further. On real profiles the default level took 45% longer (10.9 ms against 7.6 ms per body, inside
// the request) for 2% less space (ratio 0.51 against 0.54).
var zstdEncoder, _ = zstd.NewWriter(nil,
	zstd.WithEncoderLevel(zstd.SpeedFastest),
	zstd.WithEncoderConcurrency(codecConcurrency),
	zstd.WithWindowSize(1<<20),
	zstd.WithLowerEncoderMem(true),
)

// The memory cap also stops a corrupt value from making the decoder allocate up to its 64 GB default. Values written
// with the older 4 MB window still decode.
var zstdDecoder, _ = zstd.NewReader(nil,
	zstd.WithDecoderConcurrency(codecConcurrency),
	zstd.WithDecoderLowmem(true),
	zstd.WithDecoderMaxMemory(256<<20),
)

const zstdMagic = "\x28\xb5\x2f\xfd"

func compressValue(value interface{}) interface{} {
	if src, ok := compressSource(value); ok {
		return zstdEncoder.EncodeAll(src, nil)
	}
	return value
}

// compressSource returns the bytes of a value big enough to compress. A string's bytes are read in place: EncodeAll
// only reads its input.
func compressSource(value interface{}) ([]byte, bool) {
	switch v := value.(type) {
	case string:
		if len(v) >= compressMinBytes {
			return unsafe.Slice(unsafe.StringData(v), len(v)), true
		}
	case []byte:
		if len(v) >= compressMinBytes {
			return v, true
		}
	}
	return nil, false
}

// Compressed values only live until the SET that sends them returns, so their buffers are reused. A new buffer per
// SET was about an eighth of all allocation in production: Hypixel bodies are megabytes each. A sync.Pool didn't
// do: the GC empties it, and a busy process collects every few seconds, so most SETs still found it empty. This
// list survives collections and holds at most compressBufferSlots buffers.
var compressBuffers = make(chan []byte, compressBufferSlots)

const (
	// compressBufferSlots covers the SETs that run at once in a busy process.
	compressBufferSlots = 32
	// Buffers bigger than this are dropped rather than kept, so a rare huge value doesn't stay pinned. Together
	// the list holds at most 32 x 4 MB.
	maxPooledCompressBuffer = 4 << 20
)

// compressValuePooled is compressValue into a reused buffer. Call release once nothing reads the value any more.
func compressValuePooled(value interface{}) (out interface{}, release func()) {
	src, ok := compressSource(value)
	if !ok {
		return value, func() {}
	}
	var buf []byte
	select {
	case buf = <-compressBuffers:
	default:
	}
	buf = zstdEncoder.EncodeAll(src, buf[:0])
	return buf, func() {
		if cap(buf) > maxPooledCompressBuffer {
			return
		}
		select {
		case compressBuffers <- buf:
		default:
		}
	}
}

// decompressValue passes plain values through, so keys written before compression still read fine.
func decompressValue(value string) (string, error) {
	if !strings.HasPrefix(value, zstdMagic) {
		return value, nil
	}
	out, err := zstdDecoder.DecodeAll([]byte(value), nil)
	return string(out), err
}

func InitRedis(addr string, password string, db int) error {
	clientMutex.Lock()
	defer clientMutex.Unlock()

	poolSize := redisOptionInt("REDIS_POOL_SIZE", 25)
	minIdleConns := redisOptionInt("REDIS_MIN_IDLE_CONNS", 10)
	poolTimeoutSeconds := redisOptionInt("REDIS_POOL_TIMEOUT_SECONDS", 2)

	redisClient = redis.NewClient(&redis.Options{
		Addr:            addr,
		Password:        password,
		DB:              db,
		PoolSize:        poolSize,
		MinIdleConns:    minIdleConns,
		MaxRetries:      3,
		PoolTimeout:     time.Duration(poolTimeoutSeconds) * time.Second,
		ConnMaxIdleTime: time.Minute * 5,
		DialTimeout:     time.Second * 5,
		ReadTimeout:     time.Second * 3,
		WriteTimeout:    time.Second * 3,
		PoolFIFO:        false,
		// v9 ignores context deadlines unless this is set; v8 always honored them.
		ContextTimeoutEnabled: true,
	})
	redisClient.AddHook(telemetry.RedisHook())

	// Retry ping in case Redis is still loading its dataset
	maxRetries := 30
	for i := 0; i < maxRetries; i++ {
		ctxTimeout, cancel := context.WithTimeout(ctx, time.Second*5)
		_, err := redisClient.Ping(ctxTimeout).Result()
		cancel()
		if err == nil {
			break
		}
		if i == maxRetries-1 {
			_ = redisClient.Close()
			redisClient = nil
			return fmt.Errorf("could not connect to Redis: %v", err)
		}
		fmt.Printf("[REDIS] Waiting for Redis to be ready (attempt %d/%d): %v\n", i+1, maxRetries, err)
		time.Sleep(time.Second * 2)
	}

	fmt.Print("[REDIS] Redis connected successfully\n")

	return nil
}

func Get(key string) (string, error) {
	return GetContext(context.Background(), key)
}

func GetContext(ctx context.Context, key string) (string, error) {
	val, err := getRaw(ctx, key)
	if err != nil || val == "" {
		return "", err
	}
	return decompressValue(val)
}

// GetBytesContext is GetContext for callers that parse the value. It skips the string copies GetContext makes,
// which matter for multi-megabyte profile bodies. A missing key returns nil.
func GetBytesContext(ctx context.Context, key string) ([]byte, error) {
	val, err := getRaw(ctx, key)
	if err != nil || val == "" {
		return nil, err
	}
	// The string is a fresh allocation go-redis made for this reply, held nowhere else, so its bytes are handed out
	// in place rather than copied: the response cache reads entries of a megabyte or more.
	raw := unsafe.Slice(unsafe.StringData(val), len(val))
	if strings.HasPrefix(val, zstdMagic) {
		return zstdDecoder.DecodeAll(raw, nil)
	}
	return raw, nil
}

// getRaw returns the stored value as is, or "" when the key is missing.
func getRaw(ctx context.Context, key string) (string, error) {
	client, err := getRedisClient()
	if err != nil {
		return "", err
	}

	val, err := client.Get(ctx, key).Result()
	if err != nil {
		if err == redis.Nil {
			return "", nil
		}
		return "", fmt.Errorf("could not get value from Redis: %v", err)
	}
	return val, nil
}

func GetManyContext(ctx context.Context, keys []string) (map[string]string, error) {
	result := make(map[string]string, len(keys))
	if len(keys) == 0 {
		return result, nil
	}

	client, err := getRedisClient()
	if err != nil {
		return result, err
	}

	values, err := client.MGet(ctx, keys...).Result()
	if err != nil {
		return result, fmt.Errorf("could not get values from Redis: %v", err)
	}

	for i, value := range values {
		str, ok := value.(string)
		if !ok || str == "" {
			continue
		}
		str, err := decompressValue(str)
		if err != nil {
			continue
		}
		result[keys[i]] = str
	}

	return result, nil
}

// Redis returns the shared client for callers that need commands beyond Get and Set.
func Redis() (*redis.Client, error) {
	return getRedisClient()
}

func getRedisClient() (*redis.Client, error) {
	clientMutex.RLock()
	client := redisClient
	clientMutex.RUnlock()

	if client == nil {
		return nil, fmt.Errorf("redis client not initialized. Call InitRedis() first")
	}
	return client, nil
}

// CloseRedis closes the shared client during shutdown.
func CloseRedis() {
	clientMutex.Lock()
	defer clientMutex.Unlock()
	if redisClient != nil {
		_ = redisClient.Close()
		redisClient = nil
	}
}

func redisOptionInt(name string, fallback int) int {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func Set(key string, value interface{}, expirationSeconds int) error {
	return SetContext(context.Background(), key, value, expirationSeconds)
}

func SetManyContext(ctx context.Context, values map[string]interface{}, expirationSeconds int) error {
	if len(values) == 0 {
		return nil
	}

	client, err := getRedisClient()
	if err != nil {
		return err
	}

	expiration := time.Duration(expirationSeconds) * time.Second
	pipe := client.Pipeline()
	for key, value := range values {
		pipe.Set(ctx, key, compressValue(value), expiration)
	}
	_, err = pipe.Exec(ctx)
	if err != nil {
		return fmt.Errorf("could not set values in Redis: %v", err)
	}
	return nil
}

func SetContext(ctx context.Context, key string, value interface{}, expirationSeconds int) error {
	// go-redis writes the command on this goroutine, retries included, so the buffer is free once Set returns.
	compressed, release := compressValuePooled(value)
	defer release()
	return setContext(ctx, key, compressed, expirationSeconds)
}

// SetRawContext stores value as is, for values already compressed in another format.
func SetRawContext(ctx context.Context, key string, value []byte, expirationSeconds int) error {
	return setContext(ctx, key, value, expirationSeconds)
}

func setContext(ctx context.Context, key string, value interface{}, expirationSeconds int) error {
	client, err := getRedisClient()
	if err != nil {
		return err
	}

	expiration := time.Duration(expirationSeconds) * time.Second
	err = client.Set(ctx, key, value, expiration).Err()
	if err != nil {
		return fmt.Errorf("could not set value in Redis: %v", err)
	}
	return nil
}
