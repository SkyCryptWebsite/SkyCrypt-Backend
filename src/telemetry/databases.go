package telemetry

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// RedisHook traces and measures every Redis command. Keys and values are never exported, only the kind of key.
func RedisHook() redis.Hook { return redisHook{} }

type redisHook struct{}

func (redisHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}

func (redisHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		p := current.Load()
		if p == nil {
			return next(ctx, cmd)
		}
		operation := strings.ToUpper(cmd.Name())
		call := p.startDatabaseCall(ctx, "redis", operation)
		err := next(call.ctx, cmd)
		if group := redisKeyGroup(operation, cmd); group != "" {
			call.span.SetAttributes(attribute.String("skycrypt.cache.group", group))
			p.countLookups(ctx, group, cmd, err)
		}
		call.end(err)
		return err
	}
}

func (redisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		p := current.Load()
		if p == nil {
			return next(ctx, cmds)
		}
		call := p.startDatabaseCall(ctx, "redis", "PIPELINE")
		call.span.SetAttributes(attribute.Int("db.operation.batch.size", len(cmds)))
		err := next(call.ctx, cmds)
		call.end(err)
		return err
	}
}

// redisKeyGroup is the part of a cache key before the first colon, such as "profiles".
func redisKeyGroup(operation string, cmd redis.Cmder) string {
	switch operation {
	case "GET", "SET", "MGET":
	default:
		return ""
	}
	args := cmd.Args()
	if len(args) < 2 {
		return ""
	}
	key, _ := args[1].(string)
	group, _, ok := strings.Cut(key, ":")
	if !ok {
		return ""
	}
	return strings.Clone(group)
}

func (p *pipeline) countLookups(ctx context.Context, group string, cmd redis.Cmder, err error) {
	hits, misses := 0, 0
	switch cmd := cmd.(type) {
	case *redis.StringCmd:
		if err == nil {
			hits = 1
		} else if errors.Is(err, redis.Nil) {
			misses = 1
		}
	case *redis.SliceCmd:
		for _, value := range cmd.Val() {
			if value == nil {
				misses++
			} else {
				hits++
			}
		}
	}
	for result, count := range map[string]int{"hit": hits, "miss": misses} {
		if count > 0 {
			p.instruments.cacheLookups.Add(ctx, int64(count), metric.WithAttributes(
				attribute.String("skycrypt.cache.group", group), attribute.String("skycrypt.cache.result", result)))
		}
	}
}

// PostgresTracer traces and measures queries and batches. Statements are exported, their arguments aren't.
type PostgresTracer struct{}

var (
	_ pgx.QueryTracer = PostgresTracer{}
	_ pgx.BatchTracer = PostgresTracer{}
)

type databaseCallKey struct{}

func (PostgresTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return startPostgresCall(ctx, statementName(data.SQL), data.SQL)
}

func (PostgresTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	endPostgresCall(ctx, data.Err)
}

func (PostgresTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return startPostgresCall(ctx, "BATCH", "")
}

func (PostgresTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (PostgresTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	endPostgresCall(ctx, data.Err)
}

func startPostgresCall(ctx context.Context, operation, statement string) context.Context {
	p := current.Load()
	if p == nil {
		return ctx
	}
	call := p.startDatabaseCall(ctx, "postgresql", operation)
	if statement != "" && call.span.IsRecording() {
		call.span.SetAttributes(text("db.query.text", strings.Join(strings.Fields(statement), " ")))
	}
	return context.WithValue(call.ctx, databaseCallKey{}, call)
}

func endPostgresCall(ctx context.Context, err error) {
	if call, ok := ctx.Value(databaseCallKey{}).(*databaseCall); ok {
		call.end(err)
	}
}

// statementName is a query's first word. Anything unexpected becomes OTHER, so metrics keep few series.
func statementName(sql string) string {
	word, _, _ := strings.Cut(strings.TrimSpace(sql), " ")
	switch word = strings.ToUpper(strings.TrimSpace(word)); word {
	case "SELECT", "INSERT", "UPDATE", "DELETE", "WITH", "BEGIN", "COMMIT", "ROLLBACK", "CREATE", "ALTER", "DROP", "TRUNCATE", "VACUUM":
		return word
	}
	return "OTHER"
}

type databaseCall struct {
	pipeline *pipeline
	ctx      context.Context
	span     trace.Span
	start    time.Time
	attrs    []attribute.KeyValue
}

func (p *pipeline) startDatabaseCall(ctx context.Context, system, operation string) *databaseCall {
	call := &databaseCall{pipeline: p, start: time.Now(), attrs: []attribute.KeyValue{
		attribute.String("db.system.name", system),
		attribute.String("db.operation.name", operation),
	}}
	call.ctx, call.span = p.startClientSpan(ctx, operation)
	call.span.SetAttributes(call.attrs...)
	return call
}

func (c *databaseCall) end(err error) {
	// A missing key or row is an answer, not a failure.
	if err != nil && !errors.Is(err, redis.Nil) && !errors.Is(err, pgx.ErrNoRows) {
		c.attrs = append(c.attrs, attribute.String("error.type", errorType(err)))
		recordError(c.span, err)
	}
	c.pipeline.instruments.dbDuration.Record(c.ctx, time.Since(c.start).Seconds(), metric.WithAttributes(c.attrs...))
	c.span.End()
}
