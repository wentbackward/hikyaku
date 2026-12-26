package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/wentbackward/hikyaku/internal/config"
)

// A panic anywhere in the proxy ends at most the request it happened in, is
// logged without the panic's text (which can quote a request) and counted,
// and leaves nothing behind: no in-flight count, no concurrency slot, no lock.

// panicText stands for request content that ended up in a panic's value.
const panicText = "PROMPT-TEXT-IN-A-PANIC"

// scriptedTransport answers with the function fn for each request.
type scriptedTransport struct {
	fn func(*http.Request) (*http.Response, error)
}

func (s *scriptedTransport) RoundTrip(r *http.Request) (*http.Response, error) { return s.fn(r) }

// containProxy is a proxy over transport fn with one backend "be" in group g
// that takes one request at a time, and what it reported.
type containProxy struct {
	srv     *Server
	ps      *httptest.Server
	log     *syncBuffer
	metrics loopMetricsReader

	mu     sync.Mutex
	events []UsageEvent
}

func newContainProxy(t *testing.T, lane encodingLane, timeoutSec int, fn func(*http.Request) (*http.Response, error), opts ...Option) *containProxy {
	t.Helper()
	cfg, err := config.Parse(fmt.Appendf(nil, `
server: {allow_plaintext: true}
backends:
  - {id: be, type: %s, base_url: "https://upstream.invalid", group: g, timeout_seconds: %d, max_concurrency: 1}
groups:
  g: {strategy: least_loaded, health_check: {enabled: "false"}}
routes:
  - {virtual_model: m, backend_group: g, real_model: real-m, drop_empty_content: true}
`, lane.backendType, timeoutSec))
	if err != nil {
		t.Fatal(err)
	}
	p := &containProxy{log: captureLog(t)}
	m, r := newLoopMetrics(t)
	p.metrics = r
	opts = append([]Option{
		WithTransportFactory(staticFactory{&scriptedTransport{fn}}),
		WithUsageObserver(func(ev UsageEvent) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.events = append(p.events, ev)
		}),
	}, opts...)
	p.srv = New("test", "test", cfg, m, nil, opts...)
	t.Cleanup(func() { p.srv.Balancer().Stop() })
	mux := http.NewServeMux()
	p.srv.RegisterRoutes(mux)
	p.ps = httptest.NewServer(mux) // logs through the standard logger, which the tests read
	t.Cleanup(p.ps.Close)
	return p
}

// send posts one request and returns the status, the body and the error that
// ended the exchange (status 0: no response at all).
func (p *containProxy) send(t *testing.T, lane encodingLane) (status int, body string, err error) {
	t.Helper()
	resp, err := rawClient.Post(p.ps.URL+lane.path, "application/json", bytes.NewReader(encodingRequestBody(lane)))
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data), err
}

func (p *containProxy) usage() []UsageEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]UsageEvent(nil), p.events...)
}

// counter is the sum of the counter name over the points that match attrs.
func (p *containProxy) counter(t *testing.T, name string, attrs map[string]string) int64 {
	t.Helper()
	var n int64
	for _, sm := range p.metrics.collect(t).ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || m.Name != name {
				continue
			}
			for _, dp := range sum.DataPoints {
				if attrsMatch(dp.Attributes, attrs) {
					n += dp.Value
				}
			}
		}
	}
	return n
}

func (p *containProxy) recovered(t *testing.T, where string) int64 {
	t.Helper()
	return p.counter(t, "hikyaku_panics_recovered_total", map[string]string{"where": where})
}

// checkSettled waits until no request is counted in flight any more, and
// checks that the log names where the code panicked (or, with wantLogged
// false, has nothing of it) and never carries the panic's text.
func (p *containProxy) checkSettled(t *testing.T, wantLogged bool) {
	t.Helper()
	waitFor(t, "the request to be given back", func() bool {
		return p.srv.Balancer().TotalInFlight() == 0 && p.counter(t, "llm_active_requests", nil) == 0 && p.srv.bufferedBytes.Load() == 0
	})
	logged := p.log.String()
	if strings.Contains(logged, panicText) {
		t.Errorf("the log carries the panic's text:\n%s", logged)
	}
	if got := strings.Contains(logged, "contain_test.go:") || strings.Contains(logged, "contain_capture_debug_test.go:"); got != wantLogged {
		t.Errorf("the log names where the code panicked: %v, want %v:\n%s", got, wantLogged, logged)
	}
}

func laneAnswer(lane encodingLane, body io.Reader) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, ContentLength: -1,
		Header: http.Header{"Content-Type": {lane.contentType}}, Body: io.NopCloser(body),
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// panicAfter reads s, then panics.
func panicAfter(s string) io.Reader {
	return io.MultiReader(strings.NewReader(s), readerFunc(func([]byte) (int, error) { panic(panicText) }))
}

// A panic while an upstream response is read ends that response only, whether
// the idle timeout's goroutine reads it or (timeout_seconds below 0) the
// request's own. It counts as the backend's failure, and a stream that had
// begun is metered with the usage it carried so far.
func TestContain_ReaderPanicEndsOnlyThatResponse(t *testing.T) {
	for _, lane := range encodingLanes {
		for _, timeoutSec := range []int{30, -1} {
			t.Run(fmt.Sprintf("%s/timeout=%d", lane.name, timeoutSec), func(t *testing.T) {
				var broken atomic.Bool
				broken.Store(true)
				p := newContainProxy(t, lane, timeoutSec, func(*http.Request) (*http.Response, error) {
					if broken.Load() {
						return laneAnswer(lane, panicAfter(firstEvent(lane))), nil
					}
					return laneAnswer(lane, strings.NewReader(lane.payload)), nil
				})
				const strikes = 3 // consecutive failures that mark a backend unhealthy
				for range strikes {
					status, body, err := p.send(t, lane)
					if lane.streaming && (status != http.StatusOK || body != firstEvent(lane) || err == nil) {
						t.Fatalf("stream: status %d, body %q, error %v; want the first event, then a broken stream", status, body, err)
					}
					if !lane.streaming && status != http.StatusBadGateway {
						t.Fatalf("status %d, want 502", status)
					}
				}
				p.checkSettled(t, true)
				if got := p.recovered(t, "response_reader"); got != strikes {
					t.Errorf("recovered panics counted: %d, want %d", got, strikes)
				}
				if p.srv.Balancer().IsBackendHealthy("be") {
					t.Error("the backend is healthy after three failed responses")
				}
				events := p.usage()
				if len(events) != strikes || events[0].EndReason != EndUpstreamError {
					t.Errorf("usage events %+v, want %d with end reason upstream_error", events, strikes)
				}

				broken.Store(false)
				if status, body, err := p.send(t, lane); status != http.StatusOK || body != lane.payload || err != nil {
					t.Errorf("the next request: status %d, error %v, body %q", status, err, body)
				}
			})
		}
	}
}

// A reader that claims to have read more than it was given room for, or less
// than nothing, is as broken as one that panics, and ends its response only.
func TestContain_ReaderWithAnImpossibleCountEndsOnlyThatResponse(t *testing.T) {
	lane := encodingLanes[1]
	for name, count := range map[string]func(p []byte) int{
		"over the buffer": func(p []byte) int { return len(p) + 1 },
		"negative":        func([]byte) int { return -1 },
	} {
		for _, timeoutSec := range []int{30, -1} {
			t.Run(fmt.Sprintf("%s/timeout=%d", name, timeoutSec), func(t *testing.T) {
				var broken atomic.Bool
				broken.Store(true)
				p := newContainProxy(t, lane, timeoutSec, func(*http.Request) (*http.Response, error) {
					if broken.Load() {
						return laneAnswer(lane, readerFunc(func(p []byte) (int, error) { return count(p), nil })), nil
					}
					return laneAnswer(lane, strings.NewReader(lane.payload)), nil
				})
				if _, body, err := p.send(t, lane); body != "" || err == nil {
					t.Errorf("body %q, error %v; want a broken stream", body, err)
				}
				if got := p.recovered(t, "response_reader"); got != 1 {
					t.Errorf("recovered panics counted: %d, want 1", got)
				}
				if events := p.usage(); len(events) != 1 || events[0].EndReason != EndUpstreamError {
					t.Errorf("usage events %+v, want one with end reason upstream_error", events)
				}
				broken.Store(false)
				if status, body, err := p.send(t, lane); status != http.StatusOK || body != lane.payload || err != nil {
					t.Errorf("the next request: status %d, error %v, body %q", status, err, body)
				}
			})
		}
	}
}

// panickingWriter is a client's ResponseWriter that panics when the response's
// body is written.
type panickingWriter struct {
	http.ResponseWriter
	value any
}

func (w panickingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w panickingWriter) Write([]byte) (int, error)   { panic(w.value) }

// heldOpenBody sends its first bytes, then nothing until it is closed.
type heldOpenBody struct {
	io.Reader
	closeOnce sync.Once
	closed    chan struct{}
	readEnded chan struct{} // closed when the read that waited has returned
}

func newHeldOpenBody(first string) *heldOpenBody {
	b := &heldOpenBody{closed: make(chan struct{}), readEnded: make(chan struct{})}
	b.Reader = io.MultiReader(strings.NewReader(first), readerFunc(func([]byte) (int, error) {
		<-b.closed
		close(b.readEnded)
		return 0, io.ErrClosedPipe
	}))
	return b
}

func (b *heldOpenBody) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return nil
}

// A panic while a stream is written to its client, a fault or a deliberate
// abort, leaves the reverse proxy without closing the response. The stream is
// metered and counted once all the same, and the upstream is let go.
func TestContain_WriterPanicStillMetersTheStream(t *testing.T) {
	for _, lane := range encodingLanes {
		if !lane.streaming {
			continue // metered before it is written
		}
		for name, value := range map[string]any{"fault": panicText, "abort": http.ErrAbortHandler} {
			t.Run(lane.name+"/"+name, func(t *testing.T) {
				up := newHeldOpenBody(firstEvent(lane))
				t.Cleanup(func() { _ = up.Close() })
				p := newContainProxy(t, lane, 30, func(*http.Request) (*http.Response, error) {
					resp := laneAnswer(lane, nil)
					resp.Body = up
					return resp, nil
				})
				inner := p.ps.Config.Handler
				p.ps = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					inner.ServeHTTP(panickingWriter{w, value}, r)
				}))
				t.Cleanup(p.ps.Close)

				if _, _, err := p.send(t, lane); err == nil {
					t.Error("the client saw a clean end")
				}
				p.checkSettled(t, name == "fault")
				if events := p.usage(); len(events) != 1 || events[0].EndReason != EndClientDisconnect {
					t.Errorf("usage events %+v, want one with end reason client_disconnect", events)
				}
				if got := p.counter(t, "llm_requests_total", nil); got != 1 {
					t.Errorf("requests counted: %d, want 1", got)
				}
				if !p.srv.Balancer().IsBackendHealthy("be") {
					t.Error("the client's side counted against the backend")
				}
				select {
				case <-up.readEnded:
				case <-time.After(5 * time.Second):
					t.Error("the upstream body is still open and being read")
				}
			})
		}
	}
}

// A panic in the request's own goroutine ends that request; the count and the
// concurrency slot it held are free for the next one.
func TestContain_RequestPanicGivesBackWhatItHeld(t *testing.T) {
	lane := encodingLanes[0]
	var broken atomic.Bool
	broken.Store(true)
	p := newContainProxy(t, lane, 30, func(*http.Request) (*http.Response, error) {
		if broken.Load() {
			panic(errors.New(panicText))
		}
		return laneAnswer(lane, strings.NewReader(lane.payload)), nil
	})
	if status, _, err := p.send(t, lane); status != 0 || err == nil {
		t.Errorf("status %d, error %v; want a closed connection", status, err)
	}
	p.checkSettled(t, true)
	if got := p.recovered(t, "request"); got != 1 {
		t.Errorf("recovered panics counted: %d, want 1", got)
	}
	if events := p.usage(); len(events) != 1 || events[0].EndReason != EndUpstreamError {
		t.Errorf("usage events %+v, want one with end reason upstream_error", events)
	}
	if !p.srv.Balancer().IsBackendHealthy("be") {
		t.Error("the proxy's own fault counted against the backend")
	}
	broken.Store(false)
	if status, _, err := p.send(t, lane); status != http.StatusOK || err != nil {
		t.Errorf("the next request: status %d, error %v", status, err)
	}
}

// http.ErrAbortHandler is how a handler ends a request on purpose: it closes
// the connection, and is neither logged nor counted as a fault.
func TestContain_ErrAbortHandlerStillAbortsQuietly(t *testing.T) {
	lane := encodingLanes[0]
	for name, p := range map[string]*containProxy{
		"transport": newContainProxy(t, lane, 30, func(*http.Request) (*http.Response, error) { panic(http.ErrAbortHandler) }),
		"usage observer": newContainProxy(t, lane, 30, func(*http.Request) (*http.Response, error) {
			return laneAnswer(lane, strings.NewReader(lane.payload)), nil
		}, WithUsageObserver(func(UsageEvent) { panic(http.ErrAbortHandler) })),
	} {
		t.Run(name, func(t *testing.T) {
			if status, _, err := p.send(t, lane); status != 0 || err == nil {
				t.Errorf("status %d, error %v; want a closed connection", status, err)
			}
			p.checkSettled(t, false)
			if got := p.counter(t, "hikyaku_panics_recovered_total", nil); got != 0 {
				t.Errorf("recovered panics counted: %d, want 0", got)
			}
		})
	}
}

// A response whose usage could not be handed to the observer is not served.
// A stream has been sent by then: it is accounted for like any other, and
// the loss is counted.
func TestContain_UsageObserverPanicNeverServesUnmetered(t *testing.T) {
	for _, lane := range encodingLanes {
		t.Run(lane.name, func(t *testing.T) {
			p := newContainProxy(t, lane, 30, func(*http.Request) (*http.Response, error) {
				return laneAnswer(lane, strings.NewReader(lane.payload)), nil
			}, WithUsageObserver(func(UsageEvent) { panic(panicText) }))
			status, body, _ := p.send(t, lane)
			if !lane.streaming && (status != http.StatusBadGateway || strings.Contains(body, `"ok"`)) {
				t.Errorf("status %d, body %q; want a 502 without the answer", status, body)
			}
			if lane.streaming && body != lane.payload {
				t.Errorf("stream body %q", body)
			}
			p.checkSettled(t, true)
			if got := p.recovered(t, "usage_observer"); got != 1 {
				t.Errorf("recovered panics counted: %d, want 1", got)
			}
			if !p.srv.Balancer().IsBackendHealthy("be") {
				t.Error("the observer's fault counted against the backend")
			}
			wantStatus := map[bool]string{true: "200", false: "error"}[lane.streaming]
			if all, got := p.counter(t, "llm_requests_total", nil), p.counter(t, "llm_requests_total", map[string]string{"status": wantStatus}); all != 1 || got != 1 {
				t.Errorf("requests counted: %d, with status %s %d; want 1 and 1", all, wantStatus, got)
			}
		})
	}
}

// A request refused after its backend was picked gives the backend back.
func TestContain_RefusedRequestIsNotLeftInFlight(t *testing.T) {
	lane := encodingLanes[0]
	p := newContainProxy(t, lane, 30, func(*http.Request) (*http.Response, error) {
		return laneAnswer(lane, strings.NewReader(lane.payload)), nil
	})
	resp, err := rawClient.Post(p.ps.URL+lane.path, "application/json", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":""}]}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", resp.StatusCode)
	}
	if n := p.srv.Balancer().TotalInFlight(); n != 0 {
		t.Errorf("in flight after the refusal: %d", n)
	}
}

// A request routed to its backend directly counts in and out like one a group
// placed there: the group sees the load, and no count goes below zero.
func TestContain_DirectRouteCountsInAndOutOnItsBackend(t *testing.T) {
	lane := encodingLanes[0]
	var p *containProxy
	var during int64
	p = newContainProxy(t, lane, 30, func(*http.Request) (*http.Response, error) {
		during = p.srv.Balancer().TotalInFlight()
		return laneAnswer(lane, strings.NewReader(lane.payload)), nil
	})
	if err := apply(p.srv, applyTestConfig(t, `
server: {allow_plaintext: true}
backends:
  - {id: be, type: openai, base_url: "https://upstream.invalid", group: g}
groups:
  g: {health_check: {enabled: "false"}}
routes:
  - {virtual_model: m, backend: be, real_model: real-m}
`)); err != nil {
		t.Fatal(err)
	}
	if status, _, err := p.send(t, lane); status != http.StatusOK || err != nil {
		t.Fatalf("status %d, error %v", status, err)
	}
	p.checkSettled(t, false)
	if during != 1 {
		t.Errorf("in flight during the request: %d, want 1", during)
	}
}

// A parser that panics ends its stream at the bytes it has seen; the stream
// is still closed, so metered, and its backend released. The fault is the
// proxy's: one caller's content must not mark a backend unhealthy for all.
func TestContain_ParserPanicEndsTheStream(t *testing.T) {
	captureLog(t)
	up := &closeCounter{Reader: strings.NewReader("data: {}\n\n")}
	var closedWith error
	b := &interceptedBody{ReadCloser: up, parser: panickingParser{}, onClose: func(err error) { closedWith = err }}
	for range 2 {
		if n, err := b.Read(make([]byte, 64)); n != 0 || err == nil || errors.Is(err, io.EOF) {
			t.Errorf("Read = %d, %v; want no bytes and an error", n, err)
		}
	}
	if up.closed != 1 {
		t.Errorf("upstream closed %d times before Close, want 1", up.closed)
	}
	if err := b.Close(); err != nil {
		t.Error(err)
	}
	if closedWith == nil || classifyStreamEnd(false, closedWith, false) != outcomeNeutral {
		t.Errorf("stream closed with %v, want an error that is not the backend's failure", closedWith)
	}
}

type panickingParser struct{ streamParser }

func (panickingParser) limitErr() error                             { return nil }
func (panickingParser) feed([]byte) (forward int, abortTail []byte) { panic(panicText) }

type closeCounter struct {
	io.Reader
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

// A panic while a configuration is applied refuses it: the live one stays in
// use, whole, and the next one can be applied.
func TestContain_ApplyConfigPanicKeepsTheLiveConfig(t *testing.T) {
	lane := encodingLanes[0]
	var broken atomic.Bool
	p := newContainProxy(t, lane, 30, func(r *http.Request) (*http.Response, error) {
		if broken.Load() && r.URL.Path == "/metrics" {
			panic(panicText)
		}
		return laneAnswer(lane, strings.NewReader(lane.payload)), nil
	})
	live := p.srv.Generation()
	// The balancer scrapes once while it is built.
	next := applyTestConfig(t, `
server: {allow_plaintext: true}
backends:
  - {id: be, type: openai, base_url: "https://upstream.invalid", group: g}
groups:
  g: {metrics_scrape: {enabled: "true"}}
routes:
  - {virtual_model: m, backend_group: g, real_model: real-m}
`)
	broken.Store(true)
	if err := apply(p.srv, next); err == nil {
		t.Fatal("ApplyConfig returned nil")
	} else if strings.Contains(err.Error(), panicText) {
		t.Errorf("the error carries the panic's text: %v", err)
	}
	if got := p.srv.Generation(); got != live {
		t.Errorf("live generation %d, want %d", got.ID(), live.ID())
	}
	if got := p.recovered(t, "reload"); got != 1 {
		t.Errorf("recovered panics counted: %d, want 1", got)
	}
	if status, _, err := p.send(t, lane); status != http.StatusOK || err != nil {
		t.Errorf("a request on the live config: status %d, error %v", status, err)
	}
	broken.Store(false)
	if err := apply(p.srv, next); err != nil {
		t.Errorf("the next ApplyConfig: %v", err)
	}
	p.checkSettled(t, true)
}
