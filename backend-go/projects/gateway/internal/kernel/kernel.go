package kernel

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

// Kernel assembles the gateway HTTP boundary in the system-api-app.ts
// middleware order: request context → security headers (management prefix) →
// compression → no-store (API prefix) → routes → API 404 JSON. The
// localizeWriter and the 405→404 JSON conversion apply globally: Express
// falls through to the API 404 JSON when only the method is unmatched.

type Options struct {
	CompressionDisabled bool
	SystemAPIPrefix     string // default "/__aisys__/api"
	PublicAPIPrefix     string // default "/__aipublic__"
	ManagementPrefix    string // default "/__aisys__"
	JSONBodyLimitBytes  int64  // default 256 KiB (systemApiJsonBodyLimit)
	TrustProxyCount     int    // X-Forwarded-For entries to trust
	Readiness           func() (status int, payload any)
	// IPRateLimit mirrors app.use(systemApiPrefix, systemApiIpRateLimit):
	// applied to system API paths between the body limit and the no-store
	// middleware. Nil disables the IP rate limit.
	IPRateLimit func(http.Handler) http.Handler
}

func (o *Options) fill() {
	if o.SystemAPIPrefix == "" {
		o.SystemAPIPrefix = "/__aisys__/api"
	}
	if o.PublicAPIPrefix == "" {
		o.PublicAPIPrefix = "/__aipublic__"
	}
	if o.ManagementPrefix == "" {
		o.ManagementPrefix = "/__aisys__"
	}
	if o.JSONBodyLimitBytes <= 0 {
		o.JSONBodyLimitBytes = 256 * 1024
	}
}

type Kernel struct {
	opts     Options
	mux      *http.ServeMux
	catchAll sync.Once
	// bodyLimitOverrides 是路由级 body limit 覆盖表（键 "METHOD /path"，仅精
	// 确匹配）。装配期经 RegisterBodyLimitOverride 写入、请求期只读，与
	// Register 同一写入窗口；默认为空 = 全部路由走 JSONBodyLimitBytes，行为
	// 零变化。
	bodyLimitOverrides map[string]int64
}

func New(options Options) *Kernel {
	options.fill()
	return &Kernel{opts: options, mux: http.NewServeMux()}
}

// RegisterBodyLimitOverride 为单个 method+path 路由覆盖默认 body limit。用于
// 确需超过 JSONBodyLimitBytes 的端点（如 base64 参考图上传）：覆盖值只让请
// 求体穿过公共层，领域层自身的读取上限仍是真实上限。优先匹配原始路径，
// 否则只采用 ServeMux 匹配到的路由 pattern 对应的覆盖值。
func (k *Kernel) RegisterBodyLimitOverride(method, path string, limit int64) {
	if k.bodyLimitOverrides == nil {
		k.bodyLimitOverrides = make(map[string]int64)
	}
	k.bodyLimitOverrides[strings.ToUpper(method)+" "+path] = limit
}

// Register mounts a method+pattern handler. Patterns use Go 1.22 ServeMux
// syntax ("GET /__aisys__/api/groups/{id}").
func (k *Kernel) Register(pattern string, handler http.Handler) {
	k.mux.Handle(pattern, handler)
}

func (k *Kernel) RegisterFunc(pattern string, handler http.HandlerFunc) {
	k.mux.HandleFunc(pattern, handler)
}

// Handler returns the fully wrapped root handler.
func (k *Kernel) Handler() http.Handler {
	inner := k.rootHandler()
	// Unmatched paths (mux catch-all) and method mismatches both resolve to
	// the Node 404 JSON contract.
	fallback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := &methodContractWriter{ResponseWriter: w}
		inner.ServeHTTP(method, r)
	})
	localized := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lw := newLocalizeWriter(w)
		fallback.ServeHTTP(lw, r.WithContext(WithResponseWriter(r.Context(), lw)))
		if !lw.wroteHeader {
			lw.WriteHeader(http.StatusOK)
		}
	})
	// Recovery sits inside the request context so the panic log carries the
	// traceId and an uncommitted panic still answers the kernel JSON contract.
	return RequestContextMiddleware(k.opts.TrustProxyCount)(recoverMiddleware(localized))
}

func (k *Kernel) rootHandler() http.Handler {
	// Catch-all: Node's end-of-chain 404 JSON. Registered in New() is not
	// possible (mux not shared); guard with sync.Once for idempotency because
	// Handler() may be invoked multiple times (tests, health snapshots).
	// X01 go-only terminal state: the legacybridge fallback registration was
	// deleted with the archived Node origin, so every unmatched request takes
	// this contract.
	k.catchAll.Do(func() {
		k.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			WriteAPINotFound(w)
		})
	})
	limited := bodyLimitMiddleware(k.opts.SystemAPIPrefix, k.opts.JSONBodyLimitBytes, k.bodyLimitOverrides)(k.mux)
	rateLimited := limited
	if k.opts.IPRateLimit != nil {
		rateLimited = prefixMiddleware(k.opts.SystemAPIPrefix, k.opts.IPRateLimit)(limited)
	}
	noStore := prefixMiddleware(k.opts.SystemAPIPrefix, noStoreMiddleware)(rateLimited)
	compressed := noStore
	if !k.opts.CompressionDisabled {
		compressed = CompressionMiddleware(noStore)
	}
	return prefixMiddleware(k.opts.ManagementPrefix, ManagementSecurityHeadersMiddleware)(compressed)
}

// mountPathMatch mirrors Express app.use(prefix) layer matching: the mount
// hits the exact prefix or any deeper path, but never an adjacent path that
// merely extends the prefix text (/__aisys__/apix must not match
// /__aisys__/api). Like Express, matching runs on the raw (escaped) request
// path so an encoded %2F inside a segment stays within that segment.
func mountPathMatch(requestPath, prefix string) bool {
	if prefix == "" || prefix == "/" {
		return true
	}
	return requestPath == prefix || strings.HasPrefix(requestPath, prefix+"/")
}

func prefixMiddleware(prefix string, middleware func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if mountPathMatch(r.URL.EscapedPath(), prefix) {
				middleware(next).ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func noStoreMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// bodyLimitMiddleware wraps the request body with http.MaxBytesReader under
// the API prefixes. Decoding goes through DecodeJSON, which reports the
// handleJsonBodyError contract (413 请求体过大 / 400 请求体无效). Route-level
// overrides (RegisterBodyLimitOverride) replace the default limit for their
// exact method+path; the map is empty by default (zero behavior change).
func bodyLimitMiddleware(prefix string, limit int64, overrides map[string]int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if mountPathMatch(r.URL.EscapedPath(), prefix) && r.Body != nil {
				requestLimit := routeBodyLimit(r.Method, r.URL.EscapedPath(), limit, overrides)
				if requestLimit == limit && len(overrides) != 0 {
					if mux, ok := next.(*http.ServeMux); ok {
						_, pattern := mux.Handler(r)
						if matched, ok := overrides[pattern]; ok {
							requestLimit = matched
						}
					}
				}
				r.Body = http.MaxBytesReader(w, r.Body, requestLimit)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// routeBodyLimit 解析请求生效的 body limit：精确命中覆盖条目（方法不区分大小
// 写、路径原文相等）用覆盖值，否则回落默认上限。
func routeBodyLimit(method, path string, defaultLimit int64, overrides map[string]int64) int64 {
	if override, ok := overrides[strings.ToUpper(method)+" "+path]; ok {
		return override
	}
	return defaultLimit
}

var errBodyTooLarge = errors.New("request body too large")

// DecodeJSON parses the request body into target, mirroring express.json()
// plus handleJsonBodyError: like the Node parser it only consumes bodies
// whose media type is exactly application/json and that actually carry a
// body (type-is hasBody / shouldParse); other requests leave target
// untouched like Express' skipped parser. An empty body leaves target
// untouched; an oversized body writes 413 {"message":"请求体过大"}; malformed
// JSON writes 400 {"message":"请求体无效"}.
func DecodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	if !jsonBodyMediaType(r.Header) || !hasRequestBody(r) {
		return true
	}
	body, err := readAll(r)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		if errors.Is(err, errBodyTooLarge) {
			WriteError(w, http.StatusRequestEntityTooLarge, "请求体过大")
		} else {
			WriteError(w, http.StatusBadRequest, "请求体无效")
		}
		return false
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return true
	}
	if err := json.Unmarshal(body, target); err != nil {
		w.Header().Set("Cache-Control", "no-store")
		WriteError(w, http.StatusBadRequest, "请求体无效")
		return false
	}
	return true
}

func readAll(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, errBodyTooLarge
		}
		return nil, err
	}
	return body, nil
}

// methodContractWriter converts the Go mux 405 response into the Node
// contract: Express falls through to the 404 JSON for unmatched methods.
// Handlers that answer 405 explicitly (Node middlewares such as
// requireHelpSession write res.status(405).json(...) directly and those
// responses reach the client verbatim) opt out through
// MarkExplicitMethodContract.
type methodContractWriter struct {
	http.ResponseWriter
	converted bool
	explicit  bool
}

// MarkExplicitMethodContract implements the handler-facing opt-out.
func (m *methodContractWriter) MarkExplicitMethodContract() { m.explicit = true }

// Hijack forwards the WebSocket upgrade hijack to the wrapped writer
// （M5b2 realtime WS 面：内嵌接口不提升 Hijacker，必须显式转发）。
func (m *methodContractWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := m.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("method contract writer: 底层 writer 未实现 http.Hijacker")
	}
	return hijacker.Hijack()
}

func (m *methodContractWriter) WriteHeader(status int) {
	if status == http.StatusMethodNotAllowed && !m.converted && !m.explicit {
		m.converted = true
		header := m.Header()
		header.Del("Allow")
		header.Set("Content-Type", "application/json; charset=utf-8")
		m.ResponseWriter.WriteHeader(http.StatusNotFound)
		body, _ := json.Marshal(map[string]string{"message": "资源不存在"})
		_, _ = m.ResponseWriter.Write(body)
		return
	}
	m.ResponseWriter.WriteHeader(status)
}

func (m *methodContractWriter) Write(body []byte) (int, error) {
	if m.converted {
		return len(body), nil
	}
	return m.ResponseWriter.Write(body)
}

func (m *methodContractWriter) MarkUpstream() {
	if marker, ok := m.ResponseWriter.(UpstreamMarker); ok {
		marker.MarkUpstream()
	}
}

func (m *methodContractWriter) MarkedUpstream() bool {
	if marker, ok := m.ResponseWriter.(UpstreamMarker); ok {
		return marker.MarkedUpstream()
	}
	return false
}

// Flush forwards the flusher capability so streaming handlers below the
// compression layer can push bytes on the identity path.
func (m *methodContractWriter) Flush() {
	if flusher, ok := m.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// NotFoundHandler returns the API 404 JSON handler for catch-all mounting.
func NotFoundHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteAPINotFound(w)
	})
}

// MethodContractExempt is implemented by the kernel response wrapper so
// handler-written 405 responses bypass the global 405→404 fallback.
type MethodContractExempt interface {
	MarkExplicitMethodContract()
}

// MarkExplicitMethodContract flags the response so a subsequent explicit 405
// write reaches the client verbatim (Node middlewares like requireHelpSession
// answer 405 JSON directly; only the express router's own method fallthrough
// resolves to the 404 JSON). No-op on writers without the kernel wrapper.
func MarkExplicitMethodContract(w http.ResponseWriter) {
	if exempt, ok := w.(MethodContractExempt); ok {
		exempt.MarkExplicitMethodContract()
	}
}

// HealthHandler serves the readiness contract (200 ok / 503 degraded).
func HealthHandler(readiness func() (status int, payload any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, payload := readiness()
		WriteJSON(w, status, payload)
	})
}
