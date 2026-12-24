package telemetry

import (
	"bytes"
	"context"
	"os"
	"runtime/metrics"
	"strconv"

	"go.opentelemetry.io/otel/metric"
)

type instruments struct {
	serverDuration metric.Float64Histogram
	clientDuration metric.Float64Histogram
	dbDuration     metric.Float64Histogram
	cacheLookups   metric.Int64Counter
}

// newInstruments creates the metrics, named after OpenTelemetry's semantic conventions where they have one. Unlike
// traces they count every call, so their attributes must have few values: routes and hosts, never paths or players.
func newInstruments(meter metric.Meter) (*instruments, error) {
	var ins instruments
	var err error
	seconds := metric.WithUnit("s")
	if ins.serverDuration, err = meter.Float64Histogram("http.server.request.duration", seconds,
		metric.WithDescription("Duration of requests to the backend"),
		metric.WithExplicitBucketBoundaries(.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10)); err != nil {
		return nil, err
	}
	if ins.clientDuration, err = meter.Float64Histogram("http.client.request.duration", seconds,
		metric.WithDescription("Duration of requests to Hypixel, Mojang and other services, until their headers arrive"),
		metric.WithExplicitBucketBoundaries(.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30)); err != nil {
		return nil, err
	}
	if ins.dbDuration, err = meter.Float64Histogram("db.client.operation.duration", seconds,
		metric.WithDescription("Duration of Redis commands and Postgres queries"),
		metric.WithExplicitBucketBoundaries(.0005, .001, .005, .01, .05, .1, .5, 1, 5)); err != nil {
		return nil, err
	}
	if ins.cacheLookups, err = meter.Int64Counter("skycrypt.cache.lookups",
		metric.WithDescription("Redis cache reads by kind of key and whether it was there")); err != nil {
		return nil, err
	}
	return &ins, observeRuntime(meter)
}

// observeRuntime reports the process's memory, CPU and goroutines on every export.
func observeRuntime(meter metric.Meter) error {
	bytesUnit := metric.WithUnit("By")
	rss, err := meter.Int64ObservableGauge("process.memory.usage", bytesUnit, metric.WithDescription("Resident memory"))
	if err != nil {
		return err
	}
	memory, err := meter.Int64ObservableGauge("go.memory.used", bytesUnit, metric.WithDescription("Memory held by the Go runtime"))
	if err != nil {
		return err
	}
	heap, err := meter.Int64ObservableGauge("go.memory.heap.live", bytesUnit, metric.WithDescription("Memory in heap objects"))
	if err != nil {
		return err
	}
	limit, err := meter.Int64ObservableGauge("go.memory.limit", bytesUnit, metric.WithDescription("GOMEMLIMIT"))
	if err != nil {
		return err
	}
	goroutines, err := meter.Int64ObservableGauge("go.goroutine.count")
	if err != nil {
		return err
	}
	allocated, err := meter.Int64ObservableCounter("go.memory.allocated", bytesUnit, metric.WithDescription("Memory allocated since the start"))
	if err != nil {
		return err
	}
	collections, err := meter.Int64ObservableCounter("go.gc.cycles")
	if err != nil {
		return err
	}
	_, err = meter.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		// runtime/metrics doesn't stop the world like runtime.ReadMemStats.
		samples := []metrics.Sample{
			{Name: "/memory/classes/total:bytes"},
			{Name: "/memory/classes/heap/released:bytes"},
			{Name: "/memory/classes/heap/objects:bytes"},
			{Name: "/gc/gomemlimit:bytes"},
			{Name: "/sched/goroutines:goroutines"},
			{Name: "/gc/heap/allocs:bytes"},
			{Name: "/gc/cycles/total:gc-cycles"},
		}
		metrics.Read(samples)
		value := func(i int) int64 {
			if samples[i].Value.Kind() != metrics.KindUint64 {
				return 0
			}
			return int64(samples[i].Value.Uint64())
		}
		observer.ObserveInt64(memory, value(0)-value(1))
		observer.ObserveInt64(heap, value(2))
		// Without a limit it is the largest integer.
		if value(3) < 1<<60 {
			observer.ObserveInt64(limit, value(3))
		}
		observer.ObserveInt64(goroutines, value(4))
		observer.ObserveInt64(allocated, value(5))
		observer.ObserveInt64(collections, value(6))
		if resident, ok := residentMemory(); ok {
			observer.ObserveInt64(rss, resident)
		}
		return nil
	}, rss, memory, heap, limit, goroutines, allocated, collections)
	return err
}

// residentMemory reads the process's RSS, on Linux.
func residentMemory() (int64, bool) {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0, false
	}
	fields := bytes.Fields(data)
	if len(fields) < 2 {
		return 0, false
	}
	pages, err := strconv.ParseInt(string(fields[1]), 10, 64)
	return pages * int64(os.Getpagesize()), err == nil
}
