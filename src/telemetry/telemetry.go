// Package telemetry sends logs, traces and metrics to ClickStack (HyperDX) over OTLP. It is off unless
// HYPERDX_OTLP_ENDPOINT is set, and every hook in here then costs one pointer check.
//
// Nothing here waits for the collector: each signal goes into a bounded queue that drops when it is full, and the
// export goroutines retry on their own.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/contrib/bridges/otelzap"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	serviceName = "skycrypt-backend"
	scopeName   = "skycrypt"

	// defaultSampleRate is the share of traces kept for requests that don't come from the frontend. The frontend
	// records every one of its own traces, so its requests are always kept: dropping our half would leave holes in
	// them. Direct API and asset requests have no such trace, and their logs and metrics are complete anyway.
	defaultSampleRate = 0.1

	// Queue limits. A record is 1 to 2 KB, so a dead collector costs about 16 MB of logs and 8 MB of spans at most.
	logQueueSize   = 8192
	logBatchSize   = 1024
	spanQueueSize  = 4096
	spanBatchSize  = 512
	exportInterval = 2 * time.Second
	exportTimeout  = 10 * time.Second
	metricInterval = time.Minute

	maxAttributes = 64

	// shutdownTimeout bounds the last flush, so a dead collector can't hold up a deploy.
	shutdownTimeout = 3 * time.Second
	errorLogEvery   = time.Minute

	// idleConnTimeout closes an unused connection before the collector does, which is after a minute by default.
	// The exporters keep theirs for 90s, so the metrics, sent once a minute, often went out on a connection the
	// collector was just closing. That fails with "broken pipe" and isn't retried.
	idleConnTimeout = 30 * time.Second
)

type pipeline struct {
	core        zapcore.Core
	logger      *zap.Logger
	tracer      trace.Tracer
	instruments *instruments
	shutdowns   []func(context.Context) error
}

// current is nil while telemetry is off.
var current atomic.Pointer[pipeline]

// Init starts exporting when HYPERDX_OTLP_ENDPOINT is set. It never contacts the collector itself, so it can't delay
// startup. Call it before anything prints or logs, and Shutdown before exiting.
func Init() {
	endpoint := strings.TrimRight(strings.TrimSpace(os.Getenv("HYPERDX_OTLP_ENDPOINT")), "/")
	if endpoint == "" || current.Load() != nil {
		return
	}
	if parsed, err := url.Parse(endpoint); err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		fmt.Println("[TELEMETRY] OFF: HYPERDX_OTLP_ENDPOINT is not an http(s) URL")
		return
	}
	loadSecrets()
	otel.SetErrorHandler(newErrorHandler(os.Stderr))

	p, err := newPipeline(context.Background(), endpoint, strings.TrimSpace(os.Getenv("HYPERDX_API_KEY")))
	if err != nil {
		fmt.Printf("[TELEMETRY] OFF: %s\n", scrub(err.Error()))
		return
	}
	current.Store(p)
	captureOutput()

	version, channel := releaseVersion(), environment()
	fmt.Printf("[TELEMETRY] on: sending logs, traces and metrics as %s %s (%s)\n", serviceName, version, channel)
}

// Enabled reports whether telemetry is exported.
func Enabled() bool { return current.Load() != nil }

// Core exports what is logged to it, at every level. It is nil while telemetry is off.
func Core() zapcore.Core {
	if p := current.Load(); p != nil {
		return p.core
	}
	return nil
}

// Logger only exports: use it where the forensic logger isn't running. It does nothing while telemetry is off.
func Logger() *zap.Logger {
	if p := current.Load(); p != nil {
		return p.logger
	}
	return zap.NewNop()
}

// Context is a log field that links the record to the request's trace. Other log outputs skip it.
func Context(ctx context.Context) zap.Field {
	return zap.Field{Type: zapcore.SkipType, Interface: ctx}
}

// Shutdown sends what is still queued, waiting at most shutdownTimeout.
func Shutdown() {
	p := current.Load()
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	drainOutput(ctx)
	p.shutdown(ctx)
}

func (p *pipeline) shutdown(ctx context.Context) {
	var wg sync.WaitGroup
	for _, stop := range p.shutdowns {
		wg.Go(func() {
			if err := stop(ctx); err != nil {
				otel.Handle(err)
			}
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func newPipeline(ctx context.Context, endpoint, apiKey string) (*pipeline, error) {
	headers := map[string]string{}
	if apiKey != "" {
		// HyperDX takes its ingestion key as is, without "Bearer".
		headers["authorization"] = apiKey
	}
	client := newExportClient()
	logExporter, err := otlploghttp.New(ctx,
		otlploghttp.WithEndpointURL(endpoint+"/v1/logs"),
		otlploghttp.WithHeaders(headers),
		otlploghttp.WithCompression(otlploghttp.GzipCompression),
		otlploghttp.WithHTTPClient(client),
	)
	if err != nil {
		return nil, err
	}
	traceExporter, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(endpoint+"/v1/traces"),
		otlptracehttp.WithHeaders(headers),
		otlptracehttp.WithCompression(otlptracehttp.GzipCompression),
		otlptracehttp.WithHTTPClient(client),
	)
	if err != nil {
		return nil, err
	}
	metricExporter, err := otlpmetrichttp.New(ctx,
		otlpmetrichttp.WithEndpointURL(endpoint+"/v1/metrics"),
		otlpmetrichttp.WithHeaders(headers),
		otlpmetrichttp.WithCompression(otlpmetrichttp.GzipCompression),
		otlpmetrichttp.WithHTTPClient(client),
	)
	if err != nil {
		return nil, err
	}

	res := newResource()
	logs := sdklog.NewLoggerProvider(
		sdklog.WithResource(res),
		sdklog.WithAttributeCountLimit(maxAttributes),
		// Runs first and changes the record in place, so the queue only ever holds redacted copies.
		sdklog.WithProcessor(redactor{}),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(logExporter,
			sdklog.WithMaxQueueSize(logQueueSize),
			sdklog.WithExportMaxBatchSize(logBatchSize),
			sdklog.WithExportInterval(exportInterval),
			sdklog.WithExportTimeout(exportTimeout),
		)),
	)
	traces := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(sampleRate()))),
		sdktrace.WithBatcher(traceExporter,
			sdktrace.WithMaxQueueSize(spanQueueSize),
			sdktrace.WithMaxExportBatchSize(spanBatchSize),
			sdktrace.WithBatchTimeout(exportInterval),
			sdktrace.WithExportTimeout(exportTimeout),
		),
	)
	metrics := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter,
			sdkmetric.WithInterval(metricInterval),
			sdkmetric.WithTimeout(exportTimeout),
		)),
	)

	core := otelzap.NewCore(scopeName, otelzap.WithLoggerProvider(logs))
	p := &pipeline{
		core:      core,
		logger:    zap.New(core),
		tracer:    traces.Tracer(scopeName),
		shutdowns: []func(context.Context) error{logs.Shutdown, traces.Shutdown, metrics.Shutdown},
	}
	if p.instruments, err = newInstruments(metrics.Meter(scopeName)); err != nil {
		p.shutdown(ctx)
		return nil, err
	}
	return p, nil
}

// newExportClient is the HTTP client of all exporters. It replaces their own, so it also sets their timeout.
func newExportClient() *http.Client {
	return &http.Client{
		Timeout: exportTimeout,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			ForceAttemptHTTP2:   true,
			IdleConnTimeout:     idleConnTimeout,
			TLSHandshakeTimeout: exportTimeout,
		},
	}
}

// newResource names the release the way the frontend's logger does, so one filter in ClickStack covers both.
func newResource() *resource.Resource {
	attrs := []attribute.KeyValue{
		attribute.String("service.name", serviceName),
		attribute.String("service.version", releaseVersion()),
		// Metrics of a restarted or second process must not mix with this one's.
		attribute.String("service.instance.id", uuid.NewString()),
		attribute.String("deployment.environment", environment()),
		attribute.String("deployment.environment.name", environment()),
	}
	if commit := shortCommit(); commit != "" {
		attrs = append(attrs, attribute.String("vcs.commit.id", commit))
	}
	return resource.NewSchemaless(attrs...)
}

// environment matches the frontend: sky.shiiyu.moe (stable) is "production" and cupcake is "beta".
func environment() string {
	switch channel := strings.TrimSpace(os.Getenv("RELEASE_CHANNEL")); channel {
	case "stable":
		return "production"
	case "":
		if os.Getenv("DEV") == "true" {
			return "development"
		}
		return "production"
	default:
		return channel
	}
}

func releaseVersion() string {
	if version := strings.TrimSpace(os.Getenv("RELEASE_VERSION")); version != "" {
		return version
	}
	if commit := shortCommit(); commit != "" {
		return commit
	}
	return "unknown"
}

// shortCommit has 7 characters, as on the frontend.
func shortCommit() string {
	commit := strings.TrimSpace(os.Getenv("SOURCE_COMMIT"))
	return commit[:min(len(commit), 7)]
}

func sampleRate() float64 {
	value := strings.TrimSpace(os.Getenv("HYPERDX_TRACE_SAMPLE_RATE"))
	if value == "" {
		return defaultSampleRate
	}
	rate, err := strconv.ParseFloat(value, 64)
	if err != nil || !(rate >= 0 && rate <= 1) {
		fmt.Printf("[TELEMETRY] invalid HYPERDX_TRACE_SAMPLE_RATE %q; using %v\n", value, defaultSampleRate)
		return defaultSampleRate
	}
	return rate
}

// newErrorHandler reports export failures at most once a minute. It writes to the process's own stderr, which isn't
// exported: reporting them through the exported logs would queue one more record for every failure.
func newErrorHandler(out io.Writer) otel.ErrorHandler {
	var last atomic.Int64
	return otel.ErrorHandlerFunc(func(err error) {
		if err == nil || errors.Is(err, context.Canceled) {
			return
		}
		now := time.Now().UnixNano()
		if previous := last.Load(); now-previous < int64(errorLogEvery) || !last.CompareAndSwap(previous, now) {
			return
		}
		_, _ = fmt.Fprintf(out, "[TELEMETRY] could not export: %s\n", scrub(err.Error()))
	})
}
