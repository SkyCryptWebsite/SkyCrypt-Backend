package api

import (
	"net/http"
	"skycrypt/src/forensics"
	"skycrypt/src/telemetry"
	"skycrypt/src/utility"
	"time"
)

var baseTransport = &http.Transport{
	MaxIdleConns:        100,
	MaxIdleConnsPerHost: 20,
	IdleConnTimeout:     90 * time.Second,
	TLSHandshakeTimeout: 5 * time.Second,
	DisableCompression:  false,
	ForceAttemptHTTP2:   true,
	// All requests to a host share one HTTP/2 connection. When it dies without being closed, Go keeps sending requests
	// on it and each one waits out its whole timeout. A ping after a few silent seconds finds that out, fails the
	// waiting requests at once (Hypixel requests are then retried) and makes the next one open a new connection. A slow
	// answer is fine: the server still answers pings.
	HTTP2: &http.HTTP2Config{SendPingTimeout: 5 * time.Second, PingTimeout: 3 * time.Second},
}

var HTTPClient = &http.Client{
	Transport: baseTransport,
	Timeout:   30 * time.Second,
}

func init() {
	if utility.IsForensicsEnabled() {
		HTTPClient.Transport = forensics.InstrumentedRoundTripper(baseTransport)
	}
	HTTPClient.Transport = telemetry.Transport(HTTPClient.Transport)
}
