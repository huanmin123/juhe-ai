package upstreamhttp

import (
	"context"
	"net/http"
	"net/url"
	"sync/atomic"
)

// ProxyConnectObservation records the numeric status code of the last CONNECT
// response observed by transport for one request.  The standard library
// surfaces a non-200 CONNECT as a bare reason-phrase error ("Proxy
// Authentication Required") or "unknown status code" when the phrase is
// empty, so the error text alone cannot classify every rejection.  The
// transport-level OnProxyConnectResponse hook receives the parsed response
// before that decision and stores the code here.
//
// The observation is request-scoped and must never be reused across requests:
// a dial goroutine may finish after the request has been cancelled and write
// its late CONNECT result.
type ProxyConnectObservation struct {
	statusCode atomic.Int32
}

// StatusCode returns the recorded CONNECT status code, or 0 when no CONNECT
// response was observed for the request.
func (o *ProxyConnectObservation) StatusCode() int {
	if o == nil {
		return 0
	}
	return int(o.statusCode.Load())
}

type proxyConnectObservationKey struct{}

// WithProxyConnectObservation attaches a per-request CONNECT observer to ctx.
// The transport hook only stores the status code; it never reads the response
// body, returns an error, or changes the tunnel bytes.
func WithProxyConnectObservation(ctx context.Context, observation *ProxyConnectObservation) context.Context {
	if ctx == nil || observation == nil {
		return ctx
	}
	return context.WithValue(ctx, proxyConnectObservationKey{}, observation)
}

// observeProxyConnectResponse is installed on every NewTransport transport. It
// stays inert for requests without an observer, so probe and catalog callers
// keep their exact previous behavior.
func observeProxyConnectResponse(ctx context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
	observation, _ := ctx.Value(proxyConnectObservationKey{}).(*ProxyConnectObservation)
	if observation != nil && response != nil {
		observation.statusCode.Store(int32(response.StatusCode))
	}
	return nil
}
