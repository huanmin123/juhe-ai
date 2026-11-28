package kernel

import (
	"bufio"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
)

// recoverMiddleware converts a panicking downstream handler into the kernel
// JSON error contract: the client receives 500 {"message":"服务器内部错误"}
// with the standard X-Trace-Id response header instead of net/http's
// connection-level empty reply, and the panic is logged with the request
// traceId and stack. When the handler already committed bytes (streaming
// responses), no envelope can be written — the panic is only logged; the
// response stream then ends truncated but frame-complete (net/http writes the
// chunked terminator on normal return), so protocol-level end markers (如
// SSE [DONE]) remain the authoritative completion signal for stream clients.
func recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		committed := &committedWriter{ResponseWriter: w}
		defer func() {
			if recovered := recover(); recovered != nil {
				if recovered == http.ErrAbortHandler {
					panic(recovered)
				}
				traceID := ""
				if ctx := Context(r); ctx != nil {
					traceID = ctx.TraceID
				}
				slog.Default().Error("kernel 处理器 panic 已恢复",
					"traceId", traceID, "method", r.Method, "path", r.URL.Path,
					"panic", recovered, "stack", string(debug.Stack()))
				if !committed.wrote {
					WriteError(committed, http.StatusInternalServerError, "服务器内部错误")
				}
			}
		}()
		next.ServeHTTP(committed, r)
	})
}

// committedWriter tracks whether the response started so the recovery path
// knows whether an error envelope is still possible. Flush forwards so
// streaming handlers below keep their first-byte timing.
type committedWriter struct {
	http.ResponseWriter
	wrote bool
}

// Hijack forwards the WebSocket upgrade hijack to the wrapped writer
// （M5b2 realtime WS 面：内嵌接口不提升 Hijacker，必须显式转发）。
func (c *committedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := c.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("committed writer: 底层 writer 未实现 http.Hijacker")
	}
	return hijacker.Hijack()
}

func (c *committedWriter) WriteHeader(status int) {
	c.wrote = true
	c.ResponseWriter.WriteHeader(status)
}

func (c *committedWriter) Write(body []byte) (int, error) {
	c.wrote = true
	return c.ResponseWriter.Write(body)
}

func (c *committedWriter) Flush() {
	if flusher, ok := c.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}
