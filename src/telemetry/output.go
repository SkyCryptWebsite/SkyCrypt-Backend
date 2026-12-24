package telemetry

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// Most of the backend logs with fmt.Printf("[STORE] ..."). captureOutput exports those lines too: os.Stdout becomes a
// pipe, and one goroutine copies it to the real stdout and to the log exporter. The standard log package is teed
// directly. os.Stderr stays as it is, because its writers also use a logger, and so a crash is never lost in a pipe.

// maxLineLength splits output that never ends its line.
const maxLineLength = 64 << 10

// realStdout is the process's stdout once os.Stdout is a pipe.
var realStdout atomic.Pointer[os.File]

var stdoutPipe atomic.Pointer[outputPipe]

// Stdout is the process's real stdout. What is written to it isn't exported, so a logger that already exports can
// also print without sending everything twice.
func Stdout() *os.File {
	if file := realStdout.Load(); file != nil {
		return file
	}
	return os.Stdout
}

func captureOutput() {
	log.SetOutput(&logWriter{out: log.Writer()})

	if fiber.IsChild() {
		return // Its stdout is already the main process's pipe.
	}
	pipe, err := newOutputPipe(os.Stdout)
	if err != nil {
		log.Printf("[TELEMETRY] printed lines are not exported: %v", err)
		return
	}
	realStdout.Store(os.Stdout)
	stdoutPipe.Store(pipe)
	os.Stdout = pipe.writer
}

// drainOutput waits until everything printed so far has been copied.
func drainOutput(ctx context.Context) {
	if pipe := stdoutPipe.Load(); pipe != nil {
		pipe.drain(ctx)
	}
}

type outputPipe struct {
	reader, writer *os.File
	drained        chan struct{}
}

// drainWait is how long the pipe must stay readable after a drain starts: enough to copy what is in it.
const drainWait = 50 * time.Millisecond

func newOutputPipe(out io.Writer) (*outputPipe, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	pipe := &outputPipe{reader: reader, writer: writer, drained: make(chan struct{}, 1)}
	go pipe.copyTo(out)
	return pipe, nil
}

// drain makes the copy loop report once it has caught up. Printing keeps working during and after it.
func (p *outputPipe) drain(ctx context.Context) {
	if p.reader.SetReadDeadline(time.Now().Add(drainWait)) != nil {
		return
	}
	select {
	case <-p.drained:
	case <-ctx.Done():
	}
}

func (p *outputPipe) copyTo(out io.Writer) {
	buf := make([]byte, 32<<10)
	var line []byte
	for {
		n, err := p.reader.Read(buf)
		if n > 0 {
			_, _ = out.Write(buf[:n])
			line = exportLines(line, buf[:n])
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			_ = p.reader.SetReadDeadline(time.Time{})
			select {
			case p.drained <- struct{}{}:
			default:
			}
			continue
		}
		if err != nil {
			return
		}
	}
}

// exportLines exports the complete lines of partial+chunk and returns the rest.
func exportLines(partial, chunk []byte) []byte {
	partial = append(partial, chunk...)
	rest := partial
	for {
		end := bytes.IndexByte(rest, '\n')
		if end < 0 {
			if len(rest) < maxLineLength {
				break
			}
			end = len(rest) - 1
		}
		exportLine(string(rest[:end]))
		rest = rest[end+1:]
	}
	// A progress bar never ends its line, only returns to its start: drop the versions it replaced.
	if start := bytes.LastIndexByte(rest, '\r'); start >= 0 && start < len(rest)-1 {
		rest = rest[start:]
	}
	return append(partial[:0], rest...)
}

// logWriter exports what the standard log package writes, one line per call.
type logWriter struct{ out io.Writer }

func (w *logWriter) Write(line []byte) (int, error) {
	exportLine(logDate.ReplaceAllString(string(line), ""))
	return w.out.Write(line)
}

var (
	logDate = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d `)
	ansi    = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	prefix  = regexp.MustCompile(`^\[([A-Z][A-Z0-9_-]*)\] *`)
	problem = regexp.MustCompile(`(?i)\b(error|failed|could not|invalid|panicked|refused|rejected|lost|stopped|OFF:)`)
)

// exportLine turns "[STORE] could not store x" into a warning of component "store".
func exportLine(line string) {
	p := current.Load()
	if p == nil {
		return
	}
	line = strings.TrimRight(line, "\r\n")
	line = strings.TrimSpace(ansi.ReplaceAllString(line[strings.LastIndexByte(line, '\r')+1:], ""))
	if line == "" {
		return
	}
	fields := []zap.Field{zap.String("source", "stdout")}
	if match := prefix.FindStringSubmatch(line); match != nil {
		fields = append(fields, zap.String("component", strings.ToLower(match[1])))
	}
	level := zapcore.InfoLevel
	if problem.MatchString(strings.ReplaceAll(line, "failed 0", "")) {
		level = zapcore.WarnLevel
	}
	p.logger.Log(level, line, fields...)
}
