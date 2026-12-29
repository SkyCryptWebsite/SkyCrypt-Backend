package telemetry

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

var propagator = propagation.TraceContext{}

// RequestMiddleware traces, measures and logs requests. Fast, successful item images are not logged.
func RequestMiddleware() fiber.Handler {
	return func(c fiber.Ctx) error {
		p := current.Load()
		if p == nil {
			return c.Next()
		}

		start := time.Now()
		ctx, span := p.tracer.Start(frontendTrace(c), knownMethod(c.Method()), trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		c.SetContext(ctx)

		err := c.Next()

		duration := time.Since(start)
		status := responseStatus(c, err)
		method := knownMethod(c.Method())
		route := Route(c)
		p.instruments.serverDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(
			attribute.String("http.request.method", method),
			attribute.String("http.route", route),
			attribute.Int("http.response.status_code", status),
		))

		if span.IsRecording() {
			span.SetName(method + " " + route)
			span.SetAttributes(
				attribute.String("http.request.method", method),
				attribute.String("http.route", route),
				attribute.Int("http.response.status_code", status),
				text("url.path", c.Path()),
				text("user_agent.original", c.Get(fiber.HeaderUserAgent)),
			)
			if status >= fiber.StatusInternalServerError {
				span.SetStatus(codes.Error, "")
			}
			if err != nil {
				recordError(span, err)
			}
		}
		logRequest(p, c, ctx, route, status, duration, err)
		return err
	}
}

// slowItemRequest is when a successful item image request is worth a log record.
const slowItemRequest = time.Second

func logRequest(p *pipeline, c fiber.Ctx, ctx context.Context, route string, status int, duration time.Duration, err error) {
	// Item images were almost half of all exported records. The metrics still count every one.
	if status < fiber.StatusBadRequest && duration < slowItemRequest && strings.HasPrefix(route, "/api/item/") {
		return
	}
	level := zapcore.InfoLevel
	if status >= fiber.StatusInternalServerError {
		level = zapcore.ErrorLevel
	} else if status >= fiber.StatusBadRequest {
		level = zapcore.WarnLevel
	}
	fields := []zap.Field{
		Context(ctx),
		zap.String("method", c.Method()),
		zap.String("path", c.Path()),
		zap.String("route", route),
		zap.Int("status_code", status),
		zap.Int64("duration_ms", duration.Milliseconds()),
		zap.String("user_agent", c.Get(fiber.HeaderUserAgent)),
	}
	if cache := c.GetRespHeader("X-SkyCrypt-Backend-Cache"); cache != "" {
		fields = append(fields, zap.String("cache", cache))
	}
	// Set when the response was built from stored data: when that data was fetched from Hypixel.
	if storedAt := c.GetRespHeader("X-SkyCrypt-Stale"); storedAt != "" {
		fields = append(fields, zap.String("stored_at", storedAt))
	}
	if err != nil {
		fields = append(fields, zap.Error(err))
	}
	p.logger.Log(level, "request_completed", fields...)
}

// frontendTrace continues the trace the frontend sends in traceparent. Only behind the frontend's own token: anyone
// else could use the header to have all of their requests recorded, or to add spans to someone's trace.
func frontendTrace(c fiber.Ctx) context.Context {
	ctx := c.Context()
	parent := c.Get("traceparent")
	expected := strings.TrimSpace(os.Getenv("SERVER_API_TOKEN"))
	if parent == "" || expected == "" ||
		subtle.ConstantTimeCompare([]byte(strings.TrimSpace(c.Get("X-API-Token"))), []byte(expected)) != 1 {
		return ctx
	}
	// tracestate is left out: only its sender reads it, and its strings wouldn't outlive the request.
	return propagator.Extract(ctx, propagation.MapCarrier{"traceparent": parent})
}

// Route is the pattern that served the request, such as "/api/stats/:uuid". Fiber leaves the last middleware's "/" on
// requests nothing matched, which would count them as visits to the real one.
func Route(c fiber.Ctx) string {
	route := c.Route().Path
	if route == "/" && c.Path() != "/" {
		return "unmatched"
	}
	return strings.Clone(route)
}

// responseStatus is what the client gets. Fiber's error handler answers after the middleware, so a returned error
// isn't in the response yet.
func responseStatus(c fiber.Ctx, err error) int {
	if err == nil {
		return c.Response().StatusCode()
	}
	var fiberError *fiber.Error
	if errors.As(err, &fiberError) {
		return fiberError.Code
	}
	return fiber.StatusInternalServerError
}

// knownMethod keeps made-up methods out of span names and metrics.
func knownMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return strings.Clone(method)
	}
	return "_OTHER"
}

// Transport traces and measures requests to other services. Nil means http.DefaultTransport.
func Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &tracedTransport{base: base}
}

// FrontendTransport is Transport for calls to our own frontend, which continues the trace.
func FrontendTransport() http.RoundTripper {
	return &tracedTransport{base: http.DefaultTransport, propagate: true}
}

type tracedTransport struct {
	base      http.RoundTripper
	propagate bool
}

func (t *tracedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p := current.Load()
	if p == nil {
		return t.base.RoundTrip(req)
	}

	start := time.Now()
	ctx, span := p.startClientSpan(req.Context(), req.Method)
	defer span.End()
	if t.propagate {
		req = req.Clone(ctx)
		propagator.Inject(ctx, propagation.HeaderCarrier(req.Header))
	}

	resp, err := t.base.RoundTrip(req)

	attrs := []attribute.KeyValue{
		attribute.String("http.request.method", req.Method),
		attribute.String("server.address", req.URL.Hostname()),
	}
	if err != nil {
		attrs = append(attrs, attribute.String("error.type", errorType(err)))
	} else {
		attrs = append(attrs, attribute.Int("http.response.status_code", resp.StatusCode))
		if resp.StatusCode >= http.StatusBadRequest {
			attrs = append(attrs, attribute.String("error.type", strconv.Itoa(resp.StatusCode)))
		}
	}
	p.instruments.clientDuration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attrs...))
	if span.IsRecording() {
		// The path without its query, which can hold a key.
		span.SetAttributes(append(attrs, text("url.path", req.URL.Path))...)
		if err != nil {
			recordError(span, err)
		} else if resp.StatusCode >= http.StatusBadRequest {
			span.SetStatus(codes.Error, "")
		}
	}
	return resp, err
}

// startClientSpan starts a span for a call to another service, but only inside a recorded request. Background jobs
// make thousands of calls that belong to no request; metrics and logs cover those.
func (p *pipeline) startClientSpan(ctx context.Context, name string) (context.Context, trace.Span) {
	if parent := trace.SpanFromContext(ctx); !parent.IsRecording() {
		return ctx, trace.SpanFromContext(context.Background())
	}
	return p.tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient))
}

// StartSpan times a step of a recorded request that isn't a call to another service. Call the returned function when the
// step is done.
func StartSpan(ctx context.Context, name string) func() {
	p := current.Load()
	if p == nil || !trace.SpanFromContext(ctx).IsRecording() {
		return func() {}
	}
	_, span := p.tracer.Start(ctx, name)
	return func() { span.End() }
}

func recordError(span trace.Span, err error) {
	message := scrubIPs(scrub(err.Error()))
	span.SetStatus(codes.Error, message)
	span.SetAttributes(attribute.String("error.type", errorType(err)))
}

// errorType has few values, so it also fits metrics.
func errorType(err error) string {
	var timeout interface{ Timeout() bool }
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	}
	return "error"
}
