package proxy

// How a streamed 200 that ends early counts for the balancer, end to end on
// every streamed lane: a fake upstream on a loopback port that writes the
// response by hand on a hijacked connection (so it can reset or cut it at an
// exact point), the proxy behind its own httptest server, and a real client.
//
// Every step is ordered by the bytes themselves: the upstream fails the stream
// only after the client has read the first event through the proxy, so the
// response is a 200 already being streamed, and a test reads the balancer only
// after the proxy's handler has returned, by which time the stream's close has
// recorded its outcome.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/logger"
)

// streamedLanes are the lanes whose 200 responses are streamed to the client.
func streamedLanes() []encodingLane {
	var lanes []encodingLane
	for _, lane := range encodingLanes {
		if lane.streaming {
			lanes = append(lanes, lane)
		}
	}
	return lanes
}

// firstEvent is the lane payload's first complete event: one SSE event (up to
// its blank line) or one NDJSON line. For a non-streamed lane it is the first
// half of the JSON body.
func firstEvent(lane encodingLane) string {
	if !lane.streaming {
		return lane.payload[:len(lane.payload)/2]
	}
	sep := "\n\n"
	if lane.backendType == "ollama" {
		sep = "\n"
	}
	i := strings.Index(lane.payload, sep)
	return lane.payload[:i+len(sep)]
}

// upstreamEnd is how the fake upstream ends a response after its first event.
type upstreamEnd int

const (
	endClean        upstreamEnd = iota // the rest of the payload and the final chunk
	endReset                           // a TCP reset (RST) mid-body, once released
	endTruncate                        // the connection closed mid-body, once released
	endOverLine                        // a line over the 1 MiB line cap
	endHold                            // nothing more until the proxy goes away
	endBeforeHeader                    // no response at all: hold until the proxy goes away
)

// streamPlan is one request's script: how the upstream ends the response;
// release, closed by the client once it has read the first event; arrived,
// closed by the upstream once it has read the request.
type streamPlan struct {
	end     upstreamEnd
	release chan struct{}
	arrived chan struct{}
}

func newStreamPlan(end upstreamEnd) streamPlan {
	return streamPlan{end: end, release: make(chan struct{}), arrived: make(chan struct{})}
}

// streamHealthUpstream serves one plan per request on a hijacked connection,
// with a chunked 200 response of the lane's content type (none for
// endBeforeHeader).
func streamHealthUpstream(t *testing.T, lane encodingLane, plans <-chan streamPlan) string {
	t.Helper()
	first := firstEvent(lane)
	rest := lane.payload[len(first):]
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		plan := <-plans
		conn, bw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		close(plan.arrived)
		if plan.end == endBeforeHeader {
			_, _ = io.Copy(io.Discard, conn) // until the proxy goes away
			return
		}
		chunk := func(s string) { _, _ = fmt.Fprintf(bw, "%x\r\n%s\r\n", len(s), s) }
		_, _ = fmt.Fprintf(bw, "HTTP/1.1 200 OK\r\nContent-Type: %s\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n", lane.contentType)
		chunk(first)
		_ = bw.Flush()
		switch plan.end {
		case endClean:
			chunk(rest)
			_, _ = bw.WriteString("0\r\n\r\n")
			_ = bw.Flush()
		case endReset:
			<-plan.release
			_ = conn.(*net.TCPConn).SetLinger(0) // Close sends RST, not FIN
		case endTruncate:
			<-plan.release
		case endOverLine:
			chunk(padLine(lane, mib+1024))
			_ = bw.Flush()
			_, _ = io.Copy(io.Discard, conn) // until the proxy cuts the stream
		case endHold:
			_, _ = io.Copy(io.Discard, conn) // until the proxy goes away
		}
	}))
	t.Cleanup(up.Close)
	return up.URL
}

// streamHealthProxy is a proxy whose route "m" goes to group g with the one
// backend "be" at upstreamURL, a 1 MiB line cap and the backend's
// timeout_seconds. sticky selects sticky_least_loaded (pins on the first user
// message), otherwise least_loaded. done receives once per request, after the
// proxy's handler has returned.
type streamHealthProxy struct {
	ps   *httptest.Server
	srv  *Server
	mux  *http.ServeMux // the proxy's routes, for a request served directly
	done chan struct{}
}

func newStreamHealthProxy(t *testing.T, lane encodingLane, upstreamURL string, sticky bool, timeoutSec int) *streamHealthProxy {
	t.Helper()
	strategy := "strategy: least_loaded"
	if sticky {
		strategy = `strategy: sticky_least_loaded
    affinity:
      key: first_user_message
      prefix_bytes: 1024
      ttl_seconds: 3600
      max_entries: 100`
	}
	cfg, err := config.Parse(fmt.Appendf(nil, `
server:
  allow_plaintext: true
  max_response_line_mb: 1
backends:
  - id: be
    type: %s
    base_url: %q
    group: g
    timeout_seconds: %d
groups:
  g:
    %s
    health_check:
      enabled: "false"
routes:
  - virtual_model: m
    backend_group: g
    real_model: real-m
`, lane.backendType, upstreamURL, timeoutSec, strategy))
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	m, _ := newLoopMetrics(t)
	srv := New("test", "test", cfg, m, nil)
	t.Cleanup(func() {
		if bal := srv.Balancer(); bal != nil {
			bal.Stop()
		}
	})
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	p := &streamHealthProxy{srv: srv, mux: mux, done: make(chan struct{}, 16)}
	p.ps = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { p.done <- struct{}{} }() // also on the abort panic of a failed stream
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(p.ps.Close)
	if !srv.Balancer().IsBackendHealthy("be") {
		t.Fatal("backend unhealthy before any request")
	}
	return p
}

// clientAction is what the client does once it has read the first event.
type clientAction int

const (
	clientReadToEnd  clientAction = iota // release the upstream, read on to the end
	clientDisconnect                     // cancel the request and go away
)

// stream sends one streamed request whose upstream follows end, has the
// client act once the first event arrived, and returns after the proxy's
// handler has returned.
func (p *streamHealthProxy) stream(t *testing.T, lane encodingLane, plans chan<- streamPlan, end upstreamEnd, act clientAction) {
	t.Helper()
	plan := newStreamPlan(end)
	plans <- plan
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, p.ps.URL+lane.path, bytes.NewReader(encodingRequestBody(lane)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := rawClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}
	first := firstEvent(lane)
	got := make([]byte, len(first))
	if _, err := io.ReadFull(bufio.NewReader(resp.Body), got); err != nil {
		t.Fatalf("read first event: %v", err)
	}
	if string(got) != first {
		t.Fatalf("first event %q, want %q", got, first)
	}
	switch act {
	case clientDisconnect:
		cancel()
	case clientReadToEnd:
		close(plan.release)
		_, _ = io.ReadAll(resp.Body)
	}
	p.wait(t)
}

// wait returns once the proxy's handler for the current request has returned.
func (p *streamHealthProxy) wait(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(15 * time.Second):
		t.Fatal("the proxy's handler did not return")
	}
}

// buffered sends one request on a non-streamed lane whose upstream follows
// end, released at once, and returns the status the client got once the
// proxy's handler has returned.
func (p *streamHealthProxy) buffered(t *testing.T, lane encodingLane, plans chan<- streamPlan, end upstreamEnd) int {
	t.Helper()
	plan := newStreamPlan(end)
	close(plan.release)
	plans <- plan
	req, _ := http.NewRequest(http.MethodPost, p.ps.URL+lane.path, bytes.NewReader(encodingRequestBody(lane)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := rawClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	p.wait(t)
	return resp.StatusCode
}

// strike makes one request the backend fails: a reset mid-body, on a
// streamed lane after the first event, on a non-streamed lane a 502.
func (p *streamHealthProxy) strike(t *testing.T, lane encodingLane, plans chan<- streamPlan) {
	t.Helper()
	if lane.streaming {
		p.stream(t, lane, plans, endReset, clientReadToEnd)
		return
	}
	if got := p.buffered(t, lane, plans, endReset); got != http.StatusBadGateway {
		t.Fatalf("reset non-streamed response: status %d, want 502", got)
	}
}

// cancelBeforeHeader sends one request and cancels it once the upstream has
// read it, before any response header, then waits for the proxy's handler.
func (p *streamHealthProxy) cancelBeforeHeader(t *testing.T, lane encodingLane, plans chan<- streamPlan) {
	t.Helper()
	plan := newStreamPlan(endBeforeHeader)
	plans <- plan
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, p.ps.URL+lane.path, bytes.NewReader(encodingRequestBody(lane)))
	req.Header.Set("Content-Type", "application/json")
	errc := make(chan error, 1)
	go func() {
		resp, err := rawClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		errc <- err
	}()
	select {
	case <-plan.arrived:
	case <-time.After(15 * time.Second):
		t.Fatal("the request did not reach the upstream")
	}
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("client error %v, want context.Canceled", err)
	}
	p.wait(t)
}

// failureEnds are the upstream ends that are the backend's failure.
var failureEnds = []struct {
	name string
	end  upstreamEnd
}{
	{"reset", endReset},
	{"truncated", endTruncate},
	{"over-line-cap", endOverLine},
}

// A stream the upstream resets or cuts off mid-way, like one cut off at the
// line cap, is one strike against the backend: three in a row mark it
// unhealthy, two do not.
func TestStreamHealth_UpstreamFailureMidStreamCountsAsBackendFailure(t *testing.T) {
	for _, lane := range streamedLanes() {
		for _, fe := range failureEnds {
			t.Run(lane.name+"/"+fe.name, func(t *testing.T) {
				plans := make(chan streamPlan, 1)
				p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), false, 30)
				for i := range 3 {
					if i == 2 && !p.srv.Balancer().IsBackendHealthy("be") {
						t.Fatal("two failed streams marked the backend unhealthy; it takes three")
					}
					p.stream(t, lane, plans, fe.end, clientReadToEnd)
				}
				if p.srv.Balancer().IsBackendHealthy("be") {
					t.Error("three failed streams in a row left the backend healthy; each must count as a failure")
				}
			})
		}
	}
}

// A failed stream moves the affinity pin, as a connection error does.
func TestStreamHealth_UpstreamFailureMidStreamMovesPin(t *testing.T) {
	for _, lane := range streamedLanes() {
		for _, fe := range failureEnds {
			t.Run(lane.name+"/"+fe.name, func(t *testing.T) {
				plans := make(chan streamPlan, 1)
				p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), true, 30)
				p.stream(t, lane, plans, fe.end, clientReadToEnd)
				if n := p.srv.Balancer().AffinityCacheSize(); n != 0 {
					t.Errorf("%d affinity pins after a failed stream, want 0 (the pin must move)", n)
				}
			})
		}
	}
}

// neutralCases are stream ends that are not the backend's failure: the client
// went away, or the backend's idle timeout (timeout_seconds) expired.
var neutralCases = []struct {
	name       string
	end        upstreamEnd
	act        clientAction
	timeoutSec int
}{
	{"client-disconnect", endHold, clientDisconnect, 30},
	{"idle-timeout", endHold, clientReadToEnd, 1},
}

// A client that goes away mid-stream, and a backend's idle timeout, count
// neither for nor against the backend: after two failures one of them leaves
// the backend healthy (not a failure) and a third failure then marks it
// unhealthy (not a success, which would have reset the count).
func TestStreamHealth_ClientDisconnectAndIdleTimeoutDoNotCount(t *testing.T) {
	for _, lane := range streamedLanes() {
		for _, nc := range neutralCases {
			t.Run(lane.name+"/"+nc.name, func(t *testing.T) {
				t.Parallel() // the idle timeout waits on the clock
				plans := make(chan streamPlan, 1)
				p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), false, nc.timeoutSec)
				p.stream(t, lane, plans, endReset, clientReadToEnd)
				p.stream(t, lane, plans, endReset, clientReadToEnd)
				p.stream(t, lane, plans, nc.end, nc.act)
				if !p.srv.Balancer().IsBackendHealthy("be") {
					t.Fatalf("%s counted as a backend failure", nc.name)
				}
				p.stream(t, lane, plans, endReset, clientReadToEnd)
				if p.srv.Balancer().IsBackendHealthy("be") {
					t.Errorf("%s counted as a success: it reset the failure count", nc.name)
				}
			})
		}
	}
}

// Neither moves the affinity pin.
func TestStreamHealth_ClientDisconnectAndIdleTimeoutKeepPin(t *testing.T) {
	for _, lane := range streamedLanes() {
		for _, nc := range neutralCases {
			t.Run(lane.name+"/"+nc.name, func(t *testing.T) {
				t.Parallel() // the idle timeout waits on the clock
				plans := make(chan streamPlan, 1)
				p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), true, nc.timeoutSec)
				p.stream(t, lane, plans, nc.end, nc.act)
				if n := p.srv.Balancer().AffinityCacheSize(); n != 1 {
					t.Errorf("%d affinity pins after %s, want 1 (the pin stays)", n, nc.name)
				}
			})
		}
	}
}

// A stream that ends cleanly is a success: it resets the failure count and
// keeps the pin.
func TestStreamHealth_CleanEndCountsAsSuccess(t *testing.T) {
	for _, lane := range streamedLanes() {
		t.Run(lane.name, func(t *testing.T) {
			plans := make(chan streamPlan, 1)
			p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), false, 30)
			p.stream(t, lane, plans, endReset, clientReadToEnd)
			p.stream(t, lane, plans, endReset, clientReadToEnd)
			p.stream(t, lane, plans, endClean, clientReadToEnd)
			p.stream(t, lane, plans, endReset, clientReadToEnd)
			if !p.srv.Balancer().IsBackendHealthy("be") {
				t.Error("a clean stream did not reset the failure count")
			}

			sp := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), true, 30)
			sp.stream(t, lane, plans, endClean, clientReadToEnd)
			if n := sp.srv.Balancer().AffinityCacheSize(); n != 1 {
				t.Errorf("%d affinity pins after a clean stream, want 1", n)
			}
		})
	}
}

// classifyStreamEnd decides by the end reason and the error's identity: no
// error text is consulted, and a wrapped error classifies as its cause.
func TestClassifyStreamEnd(t *testing.T) {
	reset := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	deadline := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	cases := []struct {
		name    string
		end     EndReason
		readErr error
		want    backendOutcome
	}{
		{"clean end", EndComplete, io.EOF, outcomeSuccess},
		{"stream loop abort", EndStreamLoopAbort, nil, outcomeSuccess},
		{"over a cap", EndResponseTooLarge, &responseTooLargeError{limit: limitLine, max: mib}, outcomeFailure},
		{"connection reset", EndUpstreamError, reset, outcomeFailure},
		{"wrapped reset", EndUpstreamError, fmt.Errorf("copy: %w", reset), outcomeFailure},
		{"truncated body", EndUpstreamError, io.ErrUnexpectedEOF, outcomeFailure},
		{"tls alert", EndUpstreamError, tls.AlertError(20), outcomeFailure},
		{"idle timeout", EndUpstreamError, idleTimeoutError{time.Second}, outcomeNeutral},
		{"wrapped idle timeout", EndUpstreamError, fmt.Errorf("read: %w", idleTimeoutError{time.Second}), outcomeNeutral},
		{"network deadline", EndUpstreamError, deadline, outcomeNeutral},
		{"context deadline", EndUpstreamError, context.DeadlineExceeded, outcomeNeutral},
		{"client went away", EndClientDisconnect, context.Canceled, outcomeNeutral},
		{"client write failed", EndClientDisconnect, nil, outcomeNeutral},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := classifyStreamEnd(c.end, c.readErr); got != c.want {
				t.Errorf("classifyStreamEnd(%s, %v) = %d, want %d", c.end, c.readErr, got, c.want)
			}
		})
	}
}

// bufferedLanes are the lanes whose responses are read whole before they are
// sent on.
func bufferedLanes() []encodingLane {
	var lanes []encodingLane
	for _, lane := range encodingLanes {
		if !lane.streaming {
			lanes = append(lanes, lane)
		}
	}
	return lanes
}

// A client that cancels before the response header reaches the 502 path (the
// ErrorHandler), on every lane; it is not the backend's failure: after two
// failures it leaves the backend healthy, and a third failure then marks it
// unhealthy (it was not a success either).
func TestStreamHealth_ClientCancelBeforeHeaderDoesNotCount(t *testing.T) {
	for _, lane := range encodingLanes {
		t.Run(lane.name, func(t *testing.T) {
			plans := make(chan streamPlan, 1)
			p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), false, 30)
			p.strike(t, lane, plans)
			p.strike(t, lane, plans)
			p.cancelBeforeHeader(t, lane, plans)
			if !p.srv.Balancer().IsBackendHealthy("be") {
				t.Fatal("a client cancel before the header counted as a backend failure")
			}
			p.strike(t, lane, plans)
			if p.srv.Balancer().IsBackendHealthy("be") {
				t.Error("a client cancel before the header counted as a success: it reset the failure count")
			}
		})
	}
}

// A client cancel before the header keeps the affinity pin.
func TestStreamHealth_ClientCancelBeforeHeaderKeepsPin(t *testing.T) {
	for _, lane := range encodingLanes {
		t.Run(lane.name, func(t *testing.T) {
			plans := make(chan streamPlan, 1)
			p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), true, 30)
			p.cancelBeforeHeader(t, lane, plans)
			if n := p.srv.Balancer().AffinityCacheSize(); n != 1 {
				t.Errorf("%d affinity pins after a client cancel before the header, want 1 (the pin stays)", n)
			}
		})
	}
}

// The backend's idle timeout while a non-streamed body is read is a 502 that
// counts neither for nor against the backend, as the same timeout mid-stream.
func TestStreamHealth_BufferedIdleTimeoutDoesNotCount(t *testing.T) {
	for _, lane := range bufferedLanes() {
		t.Run(lane.name, func(t *testing.T) {
			t.Parallel() // the idle timeout waits on the clock
			plans := make(chan streamPlan, 1)
			p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), false, 1)
			p.strike(t, lane, plans)
			p.strike(t, lane, plans)
			if got := p.buffered(t, lane, plans, endHold); got != http.StatusBadGateway {
				t.Fatalf("idle timeout: status %d, want 502", got)
			}
			if !p.srv.Balancer().IsBackendHealthy("be") {
				t.Fatal("an idle timeout counted as a backend failure")
			}
			p.strike(t, lane, plans)
			if p.srv.Balancer().IsBackendHealthy("be") {
				t.Error("an idle timeout counted as a success: it reset the failure count")
			}
		})
	}
}

// The idle timeout of a non-streamed body keeps the affinity pin.
func TestStreamHealth_BufferedIdleTimeoutKeepsPin(t *testing.T) {
	for _, lane := range bufferedLanes() {
		t.Run(lane.name, func(t *testing.T) {
			t.Parallel() // the idle timeout waits on the clock
			plans := make(chan streamPlan, 1)
			p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), true, 1)
			if got := p.buffered(t, lane, plans, endHold); got != http.StatusBadGateway {
				t.Fatalf("idle timeout: status %d, want 502", got)
			}
			if n := p.srv.Balancer().AffinityCacheSize(); n != 1 {
				t.Errorf("%d affinity pins after an idle timeout, want 1 (the pin stays)", n)
			}
		})
	}
}

// falseTimeout reports Timeout() false and wraps another error.
type falseTimeout struct{ err error }

func (e falseTimeout) Error() string { return "wrapper" }
func (e falseTimeout) Timeout() bool { return false }
func (e falseTimeout) Unwrap() error { return e.err }

// isTimeoutErr checks every error in the tree, not only the first one with a
// Timeout method.
func TestIsTimeoutErr(t *testing.T) {
	deadline := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	reset := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"idle timeout", idleTimeoutError{time.Second}, true},
		{"wrapped idle timeout", fmt.Errorf("read: %w", idleTimeoutError{time.Second}), true},
		{"network deadline", deadline, true},
		{"context deadline", context.DeadlineExceeded, true},
		{"false Timeout wrapping a deadline", falseTimeout{deadline}, true},
		{"false Timeout wrapping an idle timeout", falseTimeout{idleTimeoutError{time.Second}}, true},
		{"joined with a timeout", errors.Join(io.ErrUnexpectedEOF, deadline), true},
		{"wrapped join with a timeout", fmt.Errorf("copy: %w", errors.Join(reset, context.DeadlineExceeded)), true},
		{"false Timeout alone", falseTimeout{io.EOF}, false},
		{"connection reset", reset, false},
		{"joined without a timeout", errors.Join(reset, io.ErrUnexpectedEOF), false},
		{"context canceled", context.Canceled, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isTimeoutErr(c.err); got != c.want {
				t.Errorf("isTimeoutErr(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}

// classifyErrorResponse (the 502 path): a cap hit is a failure even when the
// client has gone too; a client that went away and a timeout are neutral;
// any other error is a connection error, a failure.
func TestClassifyErrorResponse(t *testing.T) {
	const live, gone = false, true
	reset := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	capErr := &responseTooLargeError{limit: limitBody, max: mib}
	cases := []struct {
		name string
		err  error
		gone bool
		want backendOutcome
	}{
		{"connection reset", reset, live, outcomeFailure},
		{"connection refused", &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, live, outcomeFailure},
		{"truncated body", io.ErrUnexpectedEOF, live, outcomeFailure},
		{"over the body cap", capErr, live, outcomeFailure},
		{"over the body cap, client gone", fmt.Errorf("read: %w", capErr), gone, outcomeFailure},
		{"client canceled", context.Canceled, gone, outcomeNeutral},
		{"reset after the client went away", reset, gone, outcomeNeutral},
		{"idle timeout", idleTimeoutError{time.Second}, live, outcomeNeutral},
		{"network deadline", &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, live, outcomeNeutral},
		{"dial timeout", &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, live, outcomeNeutral},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := classifyErrorResponse(c.err, c.gone); got != c.want {
				t.Errorf("classifyErrorResponse(%v) = %d, want %d", c.err, got, c.want)
			}
		})
	}
}

// brokenClient is a ResponseWriter whose every body write fails, as a client
// connection that broke: the request context is never canceled.
type brokenClient struct {
	header http.Header
	wrote  chan struct{} // closed on the first failed write
	once   bool
}

func (b *brokenClient) Header() http.Header { return b.header }
func (b *brokenClient) WriteHeader(int)     {}
func (b *brokenClient) Flush()              {}
func (b *brokenClient) Write([]byte) (int, error) {
	if !b.once {
		b.once = true
		close(b.wrote)
	}
	return 0, errors.New("broken client connection")
}

// streamToBrokenClient serves one streamed request directly on the proxy's
// routes, with a request context that is never canceled, to a client whose
// writes fail. The upstream holds after its first event, so the stream ends
// on the failed write with no upstream error.
func (p *streamHealthProxy) streamToBrokenClient(t *testing.T, lane encodingLane, plans chan<- streamPlan) {
	t.Helper()
	plans <- newStreamPlan(endHold)
	req := httptest.NewRequest(http.MethodPost, lane.path, bytes.NewReader(encodingRequestBody(lane)))
	req.Header.Set("Content-Type", "application/json")
	w := &brokenClient{header: http.Header{}, wrote: make(chan struct{})}
	p.mux.ServeHTTP(w, req)
	select {
	case <-w.wrote:
	default:
		t.Fatal("the proxy never wrote to the client")
	}
	if req.Context().Err() != nil {
		t.Fatal("the request context was canceled; this case needs it live")
	}
}

// A write to the client that fails with no cancellation and no upstream
// error is a client disconnect: neither a failure nor a success, and the pin
// stays.
func TestStreamHealth_ClientWriteFailedDoesNotCount(t *testing.T) {
	for _, lane := range streamedLanes() {
		t.Run(lane.name, func(t *testing.T) {
			plans := make(chan streamPlan, 1)
			p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), false, 30)
			p.strike(t, lane, plans)
			p.strike(t, lane, plans)
			p.streamToBrokenClient(t, lane, plans)
			if !p.srv.Balancer().IsBackendHealthy("be") {
				t.Fatal("a failed client write counted as a backend failure")
			}
			p.strike(t, lane, plans)
			if p.srv.Balancer().IsBackendHealthy("be") {
				t.Error("a failed client write counted as a success: it reset the failure count")
			}

			sp := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), true, 30)
			sp.streamToBrokenClient(t, lane, plans)
			if n := sp.srv.Balancer().AffinityCacheSize(); n != 1 {
				t.Errorf("%d affinity pins after a failed client write, want 1 (the pin stays)", n)
			}
		})
	}
}

// The stream's end reason, then its outcome, when the client goes away at the
// same time as something else happens: the order of streamEndReason decides.
// A cap hit stays the backend's failure; an upstream error seen after the
// client went away is not held against the backend. (End to end, nothing
// observable lies between the cap read and the stream's close where a test
// could cancel the request, so the ordering is pinned here.)
func TestStreamEndReason_ClientGoneRaces(t *testing.T) {
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	reset := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	cases := []struct {
		name    string
		readErr error
		ctx     context.Context
		end     EndReason
		want    backendOutcome
	}{
		{"cap hit, client gone", &responseTooLargeError{limit: limitLine, max: mib}, gone, EndResponseTooLarge, outcomeFailure},
		{"reset, client gone", reset, gone, EndClientDisconnect, outcomeNeutral},
		{"canceled read, client gone", context.Canceled, gone, EndClientDisconnect, outcomeNeutral},
		{"clean end, client gone", io.EOF, gone, EndComplete, outcomeSuccess},
		{"write failed, client live", nil, context.Background(), EndClientDisconnect, outcomeNeutral},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			end := streamEndReason(nil, c.readErr, c.ctx)
			if end != c.end {
				t.Fatalf("streamEndReason = %s, want %s", end, c.end)
			}
			if got := classifyStreamEnd(end, c.readErr); got != c.want {
				t.Errorf("classifyStreamEnd(%s) = %d, want %d", end, got, c.want)
			}
		})
	}
}

// The level-1 line of a streamed 200 names its end reason, so a stream that
// counted against the backend is not logged as a plain status=200.
func TestStreamHealth_RequestLogNamesEndReason(t *testing.T) {
	// Registered first, so it runs after t.Setenv restores LOG_LEVEL.
	t.Cleanup(logger.Reload)
	t.Setenv("LOG_LEVEL", "1")
	logger.Reload()
	lane := streamedLanes()[0]
	for _, c := range []struct {
		end    upstreamEnd
		act    clientAction
		reason EndReason
	}{
		{endClean, clientReadToEnd, EndComplete},
		{endReset, clientReadToEnd, EndUpstreamError},
		{endOverLine, clientReadToEnd, EndResponseTooLarge},
		{endHold, clientDisconnect, EndClientDisconnect},
	} {
		logs := captureLog(t)
		plans := make(chan streamPlan, 1)
		p := newStreamHealthProxy(t, lane, streamHealthUpstream(t, lane, plans), false, 30)
		p.stream(t, lane, plans, c.end, c.act)
		if line := "status=200 dur="; !strings.Contains(logs.String(), line) {
			t.Fatalf("no request line in the log:\n%s", logs.String())
		}
		if line := "stream=true end=" + string(c.reason); !strings.Contains(logs.String(), line) {
			t.Errorf("no %q in the request log:\n%s", line, logs.String())
		}
	}
}
