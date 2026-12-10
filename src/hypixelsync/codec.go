package hypixelsync

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/bytedance/sonic"
	"github.com/klauspost/compress/gzip"
)

// Item is one Hypixel response in a batch. Payload is the response's exact bytes, gzipped and then base64-encoded.
type Item struct {
	Endpoint  string            `json:"endpoint"`
	FetchedAt time.Time         `json:"fetchedAt"`
	Query     map[string]string `json:"query"`
	Payload   string            `json:"payload"`
}

type batch struct {
	Data []Item `json:"data"`
}

// syncJSON copies strings out of the input, so items stay valid after Fiber reuses the request buffer.
var syncJSON = sonic.ConfigStd

// maxBodyBytes caps one decompressed response. The largest profiles responses are a few tens of MB.
const maxBodyBytes = 256 << 20

var errBodyTooLarge = errors.New("payload is larger than the decompressed limit")

var gzipWriterPool = sync.Pool{
	New: func() any {
		writer, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression)
		return writer
	},
}

func encodePayload(body []byte) string {
	var out bytes.Buffer
	out.Grow(len(body) / 6)
	writer := gzipWriterPool.Get().(*gzip.Writer)
	defer gzipWriterPool.Put(writer)
	writer.Reset(&out)
	_, _ = writer.Write(body)
	_ = writer.Close()
	return base64.StdEncoding.EncodeToString(out.Bytes())
}

func decodePayload(payload string) ([]byte, error) {
	compressed, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return nil, err
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	body, err := io.ReadAll(io.LimitReader(reader, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBodyBytes {
		return nil, errBodyTooLarge
	}
	return body, nil
}

// successful reports whether a Hypixel body says success: true. Partners don't want failed responses.
func successful(body []byte) bool {
	node, err := sonic.Get(body, "success")
	if err != nil {
		return false
	}
	ok, err := node.Bool()
	return err == nil && ok
}
