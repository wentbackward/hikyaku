package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/wentbackward/hikyaku/internal/config"
)

// What a request costs is known only at the end of its answer. These tests have
// callers leave, and backends fail, at every point before that.

// leaveAt is the point at which a backend waits.
type leaveAt string

const (
	beforeHeader leaveAt = "before the header"
	inside       leaveAt = "inside the answer"
)

// waitingBackend is a transport whose answers stop at a point until the test
// lets them go on, or until the proxy gives the request up.
type waitingBackend struct {
	lane    encodingLane
	at      leaveAt
	end     error              // how the answer ends once it went on; nil: with its last byte
	waiting chan chan struct{} // one per request that has come to the point; close it to go on
	mu      sync.Mutex
	gaveUp  int // requests that the proxy ended
}

func newWaitingBackend(lane encodingLane, at leaveAt) *waitingBackend {
	return &waitingBackend{lane: lane, at: at, waiting: make(chan chan struct{}, 100)}
}

// wait returns nil when the answer goes on.
func (b *waitingBackend) wait(r *http.Request) error {
	goOn := make(chan struct{})
	b.waiting <- goOn
	select {
	case <-goOn:
		return nil
	case <-r.Context().Done():
		b.mu.Lock()
		b.gaveUp++
		b.mu.Unlock()
		return r.Context().Err()
	}
}

func (b *waitingBackend) RoundTrip(r *http.Request) (*http.Response, error) {
	_, _ = io.Copy(io.Discard, r.Body)
	if b.at == beforeHeader {
		if err := b.wait(r); err != nil {
			return nil, err
		}
		if b.end != nil {
			return nil, b.end
		}
		return laneAnswer(b.lane, strings.NewReader(b.lane.payload)), nil
	}
	first := firstEvent(b.lane)
	once := false
	return laneAnswer(b.lane, io.MultiReader(strings.NewReader(first), readerFunc(func([]byte) (int, error) {
		if !once {
			once = true
			if err := b.wait(r); err != nil {
				return 0, err
			}
		}
		if b.end != nil {
			return 0, b.end
		}
		return 0, io.EOF
	}), strings.NewReader(b.lane.payload[len(first):]))), nil
}

// exchangeProxy is a proxy over transport rt with backend "be" in group g.
type exchangeProxy struct {
	*Server
	mux    *http.ServeMux
	events chan UsageEvent
}

func newExchangeProxy(t *testing.T, lane encodingLane, rt http.RoundTripper, settings string) *exchangeProxy {
	t.Helper()
	cfg, err := config.Parse(fmt.Appendf(nil, `
server: {allow_plaintext: true, max_response_body_mb: 1}
backends:
  - {id: be, type: %s, base_url: "https://upstream.invalid", group: g, timeout_seconds: -1, %s}
  - {id: other, type: %s, base_url: "https://other.invalid", group: g}
groups:
  g: {strategy: least_loaded, health_check: {enabled: "false"}}
routes:
  - {virtual_model: m, backend: be, real_model: real-m}
  - {virtual_model: group, backend_group: g, real_model: real-m}
`, lane.backendType, settings, lane.backendType))
	if err != nil {
		t.Fatal(err)
	}
	p := &exchangeProxy{mux: http.NewServeMux(), events: make(chan UsageEvent, 200)}
	m, _ := newLoopMetrics(t)
	opts := []Option{WithUsageObserver(func(ev UsageEvent) { p.events <- ev })}
	if rt != nil {
		opts = append(opts, WithTransportFactory(staticFactory{rt}))
	}
	p.Server = New("test", "test", cfg, m, nil, opts...)
	t.Cleanup(p.Balancer().Stop)
	p.RegisterRoutes(p.mux)
	return p
}

// call is one caller's request.
type call struct {
	leave context.CancelFunc
	got   *httptest.ResponseRecorder
	done  chan struct{} // closed when the proxy is through with it
}

func (p *exchangeProxy) call(t *testing.T, ctx context.Context, lane encodingLane, fields map[string]any) *call {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	var sent map[string]any
	if err := json.Unmarshal(encodingRequestBody(lane), &sent); err != nil {
		t.Fatal(err)
	}
	if lane.backendType == "ollama" { // its name for max_tokens
		sent["options"] = map[string]any{"num_predict": 16}
	}
	maps.Copy(sent, fields)
	body, _ := json.Marshal(sent)
	c := &call{leave: cancel, got: httptest.NewRecorder(), done: make(chan struct{})}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, lane.path, bytes.NewReader(body))
	go func() {
		defer close(c.done)
		p.mux.ServeHTTP(c.got, req)
	}()
	return c
}

func (c *call) wait(t *testing.T) {
	t.Helper()
	receive(t, c.done, "the proxy to be through with the request")
}

func receive[T any](t *testing.T, ch <-chan T, what string) (v T) {
	t.Helper()
	select {
	case v = <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("waited in vain for %s", what)
	}
	return v
}

// only returns the one event there is once the request is over.
func (p *exchangeProxy) only(t *testing.T) UsageEvent {
	t.Helper()
	if n := len(p.events); n != 1 {
		t.Fatalf("%d usage events, want exactly 1", n)
	}
	return <-p.events
}

func forEachPoint(t *testing.T, f func(t *testing.T, lane encodingLane, at leaveAt)) {
	for _, lane := range encodingLanes {
		for _, at := range []leaveAt{beforeHeader, inside} {
			t.Run(lane.name+"/"+string(at), func(t *testing.T) { f(t, lane, at) })
		}
	}
}

func reasonAt(at leaveAt) EndReason {
	if at == beforeHeader {
		return EndClientGoneBeforeAnswer
	}
	return EndClientDisconnect
}

// A caller who leaves does not get its answer for nothing: the rest is read for
// the usage at its end, wherever the caller left and on every lane.
func TestExchange_AnswerIsReadOnForItsUsage(t *testing.T) {
	forEachPoint(t, func(t *testing.T, lane encodingLane, at leaveAt) {
		b := newWaitingBackend(lane, at)
		p := newExchangeProxy(t, lane, b, "")
		c := p.call(t, t.Context(), lane, nil)
		goOn := receive(t, b.waiting, "the backend")
		c.leave()
		close(goOn)
		c.wait(t)
		ev := p.only(t)
		if ev.PromptTokens != 11 || ev.CompletionTokens != 7 || ev.UsageSource != UsageReported || ev.EstimatedPromptTokens+ev.EstimatedCompletionTokens != 0 {
			t.Errorf("usage %d/%d %s, want 11/7 reported: %+v", ev.PromptTokens, ev.CompletionTokens, ev.UsageSource, ev)
		}
		if ev.EndReason != reasonAt(at) || ev.Status != http.StatusOK || ev.Backend != "be" || ev.VirtualModel != "m" || ev.RealModel != "real-m" {
			t.Errorf("end %q, status %d, %s/%s on %s", ev.EndReason, ev.Status, ev.VirtualModel, ev.RealModel, ev.Backend)
		}
		if n := p.readOn(); n != 0 {
			t.Errorf("%d requests still count as read on", n)
		}
		if strings.Contains(c.got.Body.String(), `7`) {
			t.Errorf("the end of the answer was still written to a caller who had left: %q", c.got.Body)
		}
	})
}

// An answer that is not read on ends at once, and what the provider did not
// report is estimated, apart from what it did.
func TestExchange_WhatIsCutOffIsEstimated(t *testing.T) {
	forEachPoint(t, func(t *testing.T, lane encodingLane, at leaveAt) {
		b := newWaitingBackend(lane, at)
		p := newExchangeProxy(t, lane, b, "finish_abandoned_seconds: 0, finish_abandoned_stream_seconds: 0")
		c := p.call(t, t.Context(), lane, nil)
		receive(t, b.waiting, "the backend")
		c.leave()
		c.wait(t)
		if b.gaveUp != 1 {
			t.Error("the request to the backend was not ended")
		}
		ev := p.only(t)
		if ev.EndReason != reasonAt(at) || ev.UsageSource != UsageEstimated {
			t.Errorf("end %q, usage %s", ev.EndReason, ev.UsageSource)
		}
		if want := map[leaveAt]int{beforeHeader: 0, inside: 200}[at]; ev.Status != want {
			t.Errorf("status %d, want %d", ev.Status, want)
		}
		// Anthropic reports the input at the start of a stream.
		if lane.name == "anthropic-stream" && at == inside {
			if ev.PromptTokens != 11 || ev.EstimatedPromptTokens != 0 {
				t.Errorf("input %d reported and %d estimated, want 11 and 0", ev.PromptTokens, ev.EstimatedPromptTokens)
			}
		} else if ev.PromptTokens != 0 || ev.EstimatedPromptTokens < 5 || ev.EstimatedPromptTokens > 50 {
			t.Errorf("input %d reported and %d estimated, want 0 and a few", ev.PromptTokens, ev.EstimatedPromptTokens)
		}
		// The first event of the other streams has the text "ok". Without a
		// stream nothing is known but the request's max_tokens.
		want, bound := int64(16), false
		if lane.streaming {
			want, bound = 0, true
			if at == inside && lane.backendType != "anthropic" {
				want, bound = 1, false
			}
		}
		if ev.CompletionTokens != 0 || ev.EstimatedCompletionTokens != want || ev.EstimateIsLowerBound != bound {
			t.Errorf("output %d reported and %d estimated (lower bound %v), want 0 and %d (%v)",
				ev.CompletionTokens, ev.EstimatedCompletionTokens, ev.EstimateIsLowerBound, want, bound)
		}
	})
}

// A backend can end its answer cleanly when the proxy closes the request. That
// does not make it a whole one.
func TestExchange_CleanEndAfterTheCutIsNotTheWholeAnswer(t *testing.T) {
	for _, lane := range encodingLanes {
		reached := make(chan struct{})
		p := newExchangeProxy(t, lane, &scriptedTransport{func(r *http.Request) (*http.Response, error) {
			return laneAnswer(lane, io.MultiReader(strings.NewReader(firstEvent(lane)), readerFunc(func([]byte) (int, error) {
				close(reached)
				<-r.Context().Done()
				return 0, io.EOF
			}))), nil
		}}, "finish_abandoned_seconds: 0, finish_abandoned_stream_seconds: 0")
		c := p.call(t, t.Context(), lane, nil)
		receive(t, reached, "the backend")
		c.leave()
		c.wait(t)
		if ev := p.only(t); ev.EndReason != EndClientDisconnect || ev.UsageSource != UsageEstimated {
			t.Errorf("%s: end %q, usage %s", lane.name, ev.EndReason, ev.UsageSource)
		}
	}
}

// Reading on ends when its time is over.
func TestExchange_ReadingOnEndsInTime(t *testing.T) {
	for _, i := range []int{0, 1} { // without a stream, and with one
		lane := encodingLanes[i]
		t.Run(lane.name, func(t *testing.T) {
			t.Parallel()
			b := newWaitingBackend(lane, inside)
			settings := "finish_abandoned_seconds: 1, finish_abandoned_stream_seconds: 300"
			if lane.streaming {
				settings = "finish_abandoned_seconds: 300, finish_abandoned_stream_seconds: 1"
			}
			p := newExchangeProxy(t, lane, b, settings)
			c := p.call(t, t.Context(), lane, nil)
			receive(t, b.waiting, "the backend")
			c.leave()
			t0 := time.Now()
			c.wait(t)
			if d := time.Since(t0); d < 900*time.Millisecond || d > 5*time.Second {
				t.Errorf("read on for %s, want 1 s", d)
			}
			if ev := p.only(t); ev.UsageSource != UsageEstimated || ev.EndReason != EndClientDisconnect {
				t.Errorf("end %q, usage %s", ev.EndReason, ev.UsageSource)
			}
		})
	}
}

// A stream that nobody asked for has the time of a stream.
func TestExchange_UnaskedStreamHasTheTimeOfAStream(t *testing.T) {
	asked, streamed := encodingLanes[0], encodingLanes[1]
	b := newWaitingBackend(streamed, inside)
	p := newExchangeProxy(t, asked, b, "finish_abandoned_stream_seconds: 0")
	c := p.call(t, t.Context(), asked, nil)
	receive(t, b.waiting, "the backend")
	c.leave()
	c.wait(t)
	if ev := p.only(t); !ev.Streamed || ev.EstimatedCompletionTokens != 1 {
		t.Errorf("streamed %v, output estimated at %d; want the one token that came", ev.Streamed, ev.EstimatedCompletionTokens)
	}
}

// The same for a stream that begins when its caller has left already.
func TestExchange_UnaskedStreamAfterTheCallerLeft(t *testing.T) {
	asked, streamed := encodingLanes[0], encodingLanes[1]
	reached, goOn := make(chan struct{}), make(chan struct{})
	p := newExchangeProxy(t, asked, &scriptedTransport{func(r *http.Request) (*http.Response, error) {
		close(reached)
		<-goOn
		return laneAnswer(streamed, io.MultiReader(strings.NewReader(firstEvent(streamed)), readerFunc(func([]byte) (int, error) {
			<-r.Context().Done()
			return 0, r.Context().Err()
		}))), nil
	}}, "finish_abandoned_stream_seconds: 0")
	c := p.call(t, t.Context(), asked, nil)
	receive(t, reached, "the backend")
	c.leave()
	waitFor(t, "the caller's leaving to be noticed", func() bool { return p.readOn() == 1 })
	close(goOn)
	c.wait(t)
	if ev := p.only(t); ev.EndReason != EndClientGoneBeforeAnswer || ev.UsageSource != UsageEstimated {
		t.Errorf("end %q, usage %s", ev.EndReason, ev.UsageSource)
	}
}

// A caller who has the whole answer and then hangs up, before the backend closes
// the stream, has a complete one.
func TestExchange_LeavingAfterTheLastByteIsComplete(t *testing.T) {
	lane := encodingLanes[1]
	reached, goOn := make(chan struct{}), make(chan struct{})
	p := newExchangeProxy(t, lane, &scriptedTransport{func(*http.Request) (*http.Response, error) {
		return laneAnswer(lane, io.MultiReader(strings.NewReader(lane.payload), readerFunc(func([]byte) (int, error) {
			close(reached)
			<-goOn
			return 0, io.EOF
		}))), nil
	}}, "")
	c := p.call(t, t.Context(), lane, nil)
	receive(t, reached, "the end of the stream")
	c.leave()
	close(goOn)
	c.wait(t)
	if ev := p.only(t); ev.EndReason != EndComplete || c.got.Body.String() != lane.payload {
		t.Errorf("end %q, want complete", ev.EndReason)
	}
}

// Someone who keeps asking and leaving has at most half of the backend's slots
// for it. The request that was left first is cut off and estimated, and other
// callers are served.
func TestExchange_CallersWhoKeepLeavingDoNotTakeTheBackend(t *testing.T) {
	lane := encodingLanes[0]
	b := newWaitingBackend(lane, beforeHeader)
	p := newExchangeProxy(t, lane, b, "max_concurrency: 4")
	left := make([]*call, 0, 10)
	for range cap(left) {
		c := p.call(t, t.Context(), lane, nil)
		receive(t, b.waiting, "a slot for the next caller")
		c.leave()
		left = append(left, c)
		if len(left) <= 2 {
			waitFor(t, "the caller's leaving to be noticed", func() bool { return p.readOn() == len(left) })
		}
		if n := len(left) - 3; n >= 0 { // the one left before the last two
			left[n].wait(t)
			if ev := p.only(t); ev.UsageSource != UsageEstimated || ev.EstimatedCompletionTokens != 16 {
				t.Errorf("request %d: usage %s, output estimated at %d", n, ev.UsageSource, ev.EstimatedCompletionTokens)
			}
		}
	}
	for range 2 { // two are read on, so there is room for two who stay
		c := p.call(t, t.Context(), lane, nil)
		close(receive(t, b.waiting, "a slot for a caller who stays"))
		c.wait(t)
		if ev := p.only(t); ev.EndReason != EndComplete || c.got.Code != http.StatusOK {
			t.Errorf("a caller who stayed: status %d, end %q", c.got.Code, ev.EndReason)
		}
	}
	for _, c := range left[8:] {
		select {
		case <-c.done:
			t.Error("fewer requests are read on than there is room for")
		default:
		}
	}
}

// With no max_concurrency there is a limit for the whole process.
func TestExchange_NumberReadOnInTheProcessIsLimited(t *testing.T) {
	lane := encodingLanes[0]
	b := newWaitingBackend(lane, beforeHeader)
	p := newExchangeProxy(t, lane, b, "")
	left := make([]*call, 0, maxAbandoned)
	for range maxAbandoned {
		c := p.call(t, t.Context(), lane, nil)
		receive(t, b.waiting, "the backend")
		c.leave()
		left = append(left, c)
		waitFor(t, "the caller's leaving to be noticed", func() bool { return p.readOn() == len(left) })
	}
	c := p.call(t, t.Context(), lane, nil)
	receive(t, b.waiting, "the backend")
	c.leave()
	left[0].wait(t)
	p.only(t)
	if n := p.readOn(); n != maxAbandoned {
		t.Errorf("%d requests are read on, want %d", n, maxAbandoned)
	}
}

func (p *exchangeProxy) readOn() int {
	p.abandoned.mu.Lock()
	defer p.abandoned.mu.Unlock()
	return len(p.abandoned.open)
}

// A shutdown does not wait for answers that nobody gets, and loses none of
// their usage.
func TestExchange_ShutdownCutsOffWhatIsReadOn(t *testing.T) {
	lane := encodingLanes[0]
	b := newWaitingBackend(lane, beforeHeader)
	p := newExchangeProxy(t, lane, b, "")
	left, stays, leavesLater := p.call(t, t.Context(), lane, nil), p.call(t, t.Context(), lane, nil), p.call(t, t.Context(), lane, nil)
	for range 3 {
		receive(t, b.waiting, "the backend")
	}
	left.leave()
	waitFor(t, "the caller's leaving to be noticed", func() bool { return p.readOn() == 1 })
	p.EndAbandoned()
	left.wait(t)
	if ev := p.only(t); ev.UsageSource != UsageEstimated {
		t.Errorf("usage %s, want estimated", ev.UsageSource)
	}
	leavesLater.leave()
	leavesLater.wait(t)
	p.only(t)
	select {
	case <-stays.done:
		t.Error("a request whose caller waits was ended")
	default:
	}
}

// A deadline, or a cause, that an embedder set ends the request at once: only
// the caller's leaving is what the proxy reads on after.
func TestExchange_EmbeddersEndIsObeyedAtOnce(t *testing.T) {
	lane := encodingLanes[0]
	for name, end := range map[string]func(context.Context) context.Context{
		"deadline": func(ctx context.Context) context.Context {
			ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			t.Cleanup(cancel)
			return ctx
		},
		"cause": func(ctx context.Context) context.Context {
			ctx, cancel := context.WithCancelCause(ctx)
			time.AfterFunc(50*time.Millisecond, func() { cancel(errors.New("over the quota")) })
			return ctx
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newWaitingBackend(lane, beforeHeader)
			p := newExchangeProxy(t, lane, b, "")
			c := p.call(t, end(t.Context()), lane, nil)
			c.wait(t)
			if ev := p.only(t); ev.UsageSource != UsageEstimated {
				t.Errorf("usage %s, want estimated", ev.UsageSource)
			}
		})
	}
}

// A backend that fails is reported with what it probably cost, once, and with
// the reason, while the caller waits and after it left.
func TestExchange_FailuresOfTheBackendAreReported(t *testing.T) {
	reset := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset")}
	for _, tc := range []struct {
		name string
		err  error
		want EndReason
	}{
		{"broke off", reset, EndUpstreamError},
		{"silent", idleTimeoutError{time.Second}, EndUpstreamTimeout},
	} {
		forEachPoint(t, func(t *testing.T, lane encodingLane, at leaveAt) {
			for _, leaves := range []bool{false, true} {
				b := newWaitingBackend(lane, at)
				b.end = tc.err
				p := newExchangeProxy(t, lane, b, "")
				c := p.call(t, t.Context(), lane, nil)
				goOn := receive(t, b.waiting, "the backend")
				want := tc.want
				if leaves {
					c.leave()
					want = reasonAt(at)
				}
				close(goOn)
				c.wait(t)
				ev := p.only(t)
				if ev.EndReason != want || ev.UsageSource != UsageEstimated {
					t.Errorf("%s, caller leaves %v: end %q, usage %s; want %q, estimated", tc.name, leaves, ev.EndReason, ev.UsageSource, want)
				}
				// Of an answer in one piece, what came counts, up to
				// max_tokens; it is more than 16 tokens long.
				if want := map[bool]int64{true: 16}[at == inside]; !lane.streaming && ev.EstimatedCompletionTokens != want {
					t.Errorf("%s: output estimated at %d, want %d", tc.name, ev.EstimatedCompletionTokens, want)
				}
			}
		})
	}
	// So it is when a stream was asked for and one object comes. (One of Ollama's
	// looks like the first line of a stream.)
	for _, i := range []int{0, 2} {
		object, stream := encodingLanes[i], encodingLanes[i+1]
		b := newWaitingBackend(object, inside)
		b.end = reset
		p := newExchangeProxy(t, stream, b, "")
		c := p.call(t, t.Context(), stream, nil)
		close(receive(t, b.waiting, "the backend"))
		c.wait(t)
		if ev := p.only(t); ev.EndReason != EndUpstreamError || ev.Streamed || ev.EstimatedCompletionTokens != 16 {
			t.Errorf("%s: end %q, streamed %v, output estimated at %d", stream.name, ev.EndReason, ev.Streamed, ev.EstimatedCompletionTokens)
		}
	}
}

// Refused answers are reported with their reason and an estimate.
func TestExchange_RefusedAnswersAreReported(t *testing.T) {
	for _, lane := range encodingLanes {
		for _, tc := range []struct {
			name   string
			answer func() *http.Response
			want   EndReason
		}{
			{"unknown encoding", func() *http.Response {
				resp := laneAnswer(lane, strings.NewReader("x"))
				resp.Header.Set("Content-Encoding", "br")
				return resp
			}, EndUndecodable},
			{"declared too large", func() *http.Response {
				resp := laneAnswer(lane, strings.NewReader("x"))
				resp.ContentLength = 2 << 20
				return resp
			}, EndResponseTooLarge},
		} {
			p := newExchangeProxy(t, lane, &scriptedTransport{func(*http.Request) (*http.Response, error) { return tc.answer(), nil }}, "")
			c := p.call(t, t.Context(), lane, nil)
			c.wait(t)
			ev := p.only(t)
			if ev.EndReason != tc.want || ev.Status != http.StatusOK || ev.UsageSource != UsageEstimated || ev.EstimatedCompletionTokens != 16 {
				t.Errorf("%s, %s: end %q, status %d, %s output %d", lane.name, tc.name, ev.EndReason, ev.Status, ev.UsageSource, ev.EstimatedCompletionTokens)
			}
			if c.got.Code != http.StatusBadGateway {
				t.Errorf("%s, %s: the caller got %d", lane.name, tc.name, c.got.Code)
			}
		}
	}
}

// An error answer costs nothing, however it is read.
func TestExchange_ErrorAnswersAreNotEstimated(t *testing.T) {
	lane := encodingLanes[0]
	p := newExchangeProxy(t, lane, &scriptedTransport{func(*http.Request) (*http.Response, error) {
		resp := laneAnswer(lane, io.MultiReader(strings.NewReader(`{"error":`), readerFunc(func([]byte) (int, error) { return 0, io.ErrUnexpectedEOF })))
		resp.StatusCode = http.StatusTooManyRequests
		return resp, nil
	}}, "")
	p.call(t, t.Context(), lane, nil).wait(t)
	if ev := p.only(t); ev.UsageSource != UsageNone || ev.EstimatedPromptTokens != 0 || ev.Status != http.StatusTooManyRequests {
		t.Errorf("status %d, usage %s, input estimated at %d", ev.Status, ev.UsageSource, ev.EstimatedPromptTokens)
	}
}

// Embeddings have no output, so none is estimated, and the estimate is not a
// lower bound for the lack of it.
func TestExchange_EmbeddingsHaveNoOutputToEstimate(t *testing.T) {
	lane := encodingLanes[0]
	lane.path = "/v1/embeddings"
	lane.payload = `{"object":"list","data":[],"usage":{"prompt_tokens":11,"total_tokens":11}}`
	for _, answers := range []bool{false, true} {
		asked := make(chan struct{}, 1)
		p := newExchangeProxy(t, lane, &scriptedTransport{func(r *http.Request) (*http.Response, error) {
			asked <- struct{}{}
			<-r.Context().Done()
			if answers { // all the same, with its usage
				return laneAnswer(lane, strings.NewReader(lane.payload)), nil
			}
			return nil, r.Context().Err()
		}}, "finish_abandoned_seconds: 0")
		c := p.call(t, t.Context(), lane, map[string]any{"input": "some text to embed"})
		receive(t, asked, "the backend")
		c.leave()
		c.wait(t)
		ev := p.only(t)
		if want := map[bool]UsageSource{false: UsageEstimated, true: UsageReported}[answers]; ev.UsageSource != want || (ev.EstimatedPromptTokens >= 5) == answers || ev.EstimatedCompletionTokens != 0 || ev.EstimateIsLowerBound {
			t.Errorf("answers %v: %s, input %d, output %d, lower bound %v; want %s and no output", answers, ev.UsageSource, ev.EstimatedPromptTokens, ev.EstimatedCompletionTokens, ev.EstimateIsLowerBound, want)
		}
	}
}

// failingWriter fails every write after the first left bytes.
type failingWriter struct {
	http.ResponseWriter
	left int
}

// failingFlusher fails every flush after the first left ones.
type failingFlusher struct {
	http.ResponseWriter
	left int
}

func (w *failingFlusher) FlushError() error {
	w.left--
	if w.left < 0 {
		return errors.New("no more")
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *failingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.left -= len(p); w.left < 0 {
		return 0, errors.New("no more")
	}
	return w.ResponseWriter.Write(p)
}

// A caller whom the proxy takes for gone can still be reading. It must see that
// its answer was cut, not an answer that ends like a whole one. The usage is
// counted all the same.
func TestExchange_ACutAnswerDoesNotLookWhole(t *testing.T) {
	lane := encodingLanes[1]
	for name, leave := range map[string]func(conn *net.TCPConn, end func()){
		"the caller closed its side":   func(conn *net.TCPConn, _ func()) { _ = conn.CloseWrite() },
		"an embedder ends the request": func(_ *net.TCPConn, end func()) { end() },
		"a write fails":                nil,
		"a flush fails":                nil,
	} {
		t.Run(name, func(t *testing.T) {
			b := newWaitingBackend(lane, inside)
			// Byte by byte, so that the usage comes after the first write that fails.
			slow := &scriptedTransport{func(r *http.Request) (*http.Response, error) {
				resp, err := b.RoundTrip(r)
				if err == nil {
					resp.Body = io.NopCloser(iotest.OneByteReader(resp.Body))
				}
				return resp, err
			}}
			p := newExchangeProxy(t, lane, slow, "finish_abandoned_stream_seconds: 30")
			end := make(chan context.CancelFunc, 1)
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx, cancel := context.WithCancel(r.Context())
				defer cancel()
				end <- cancel
				switch name {
				case "a write fails":
					w = &failingWriter{w, len(firstEvent(lane))}
				case "a flush fails":
					w = &failingFlusher{w, 1 + len(firstEvent(lane))} // the header, and each byte
				}
				p.mux.ServeHTTP(w, r.WithContext(ctx))
			}))
			t.Cleanup(front.Close)
			conn, err := net.Dial("tcp", front.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
			req, _ := http.NewRequest(http.MethodPost, front.URL+lane.path, bytes.NewReader(encodingRequestBody(lane)))
			if err := req.Write(conn); err != nil {
				t.Fatal(err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(conn), req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if _, err := io.ReadFull(resp.Body, make([]byte, len(firstEvent(lane)))); err != nil {
				t.Fatal(err)
			}
			goOn := receive(t, b.waiting, "the backend")
			if leave != nil {
				leave(conn.(*net.TCPConn), receive(t, end, "the request"))
				waitFor(t, "the caller to count as gone", func() bool { return p.readOn() == 1 })
			}
			close(goOn)
			if rest, err := io.ReadAll(resp.Body); err == nil {
				t.Errorf("the answer ended like a whole one, after %q", rest)
			}
			if ev := receive(t, p.events, "the event"); ev.EndReason != EndClientDisconnect || ev.UsageSource != UsageReported || ev.CompletionTokens != 7 {
				t.Errorf("end %q, %s, output %d; want 7 reported", ev.EndReason, ev.UsageSource, ev.CompletionTokens)
			}
		})
	}
}

// Whether a request was sent is known from its connection when there is no
// answer: over a real one, each of these is reported once.
func TestExchange_SentWithoutAnAnswerIsReported(t *testing.T) {
	lane := encodingLanes[1]
	for name, want := range map[string]EndReason{"the caller leaves": EndClientGoneBeforeAnswer, "the backend closes": EndUpstreamError} {
		t.Run(name, func(t *testing.T) {
			arrived := make(chan struct{}, 10)
			tr := realBackend(t, func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				arrived <- struct{}{}
				if want == EndClientGoneBeforeAnswer {
					<-r.Context().Done()
				}
				// Returning would send an empty 200, which can still arrive.
				panic(http.ErrAbortHandler)
			})
			p := newExchangeProxy(t, lane, tr, "finish_abandoned_seconds: 0, finish_abandoned_stream_seconds: 0")
			c := p.call(t, t.Context(), lane, nil)
			receive(t, arrived, "the request")
			if want == EndClientGoneBeforeAnswer {
				c.leave()
			}
			c.wait(t)
			if ev := p.only(t); ev.EndReason != want || ev.Status != 0 || ev.UsageSource != UsageEstimated || ev.EstimatedPromptTokens == 0 {
				t.Errorf("end %q, status %d, %s", ev.EndReason, ev.Status, ev.UsageSource)
			}
		})
	}
}

// realBackend starts a TLS server and returns a transport that leads every
// request to it.
func realBackend(t *testing.T, h http.HandlerFunc) *http.Transport {
	t.Helper()
	up := httptest.NewTLSServer(h)
	t.Cleanup(up.Close)
	tr := up.Client().Transport.(*http.Transport).Clone()
	t.Cleanup(tr.CloseIdleConnections)
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", up.Listener.Addr().String())
	}
	tr.TLSClientConfig.ServerName = "example.com"
	return tr
}

// A request that reached no backend costs nothing, so there is no event.
func TestExchange_NothingSentIsNotReported(t *testing.T) {
	lane := encodingLanes[0]
	t.Run("no connection", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		}
		// Also through a transport of an embedder's own that wraps another.
		inner := &http.Transport{DialContext: dial, DialTLSContext: dial}
		// The second time it refuses the request before it asks for a
		// connection.
		asked := false
		wrapped := &scriptedTransport{func(r *http.Request) (*http.Response, error) {
			if asked {
				return nil, errors.New("not this one")
			}
			asked = true
			return inner.RoundTrip(r)
		}}
		for name, rt := range map[string]http.RoundTripper{"own": inner, "wrapped": wrapped} {
			p := newExchangeProxy(t, lane, rt, "")
			for range 2 {
				c := p.call(t, t.Context(), lane, nil)
				c.wait(t)
				if n := len(p.events); n != 0 || c.got.Code != http.StatusBadGateway {
					t.Errorf("%s transport: status %d, %d events, want none", name, c.got.Code, n)
				}
			}
		}
	})
	t.Run("waiting for a slot", func(t *testing.T) {
		b := newWaitingBackend(lane, beforeHeader)
		p := newExchangeProxy(t, lane, b, "max_concurrency: 1")
		p.call(t, t.Context(), lane, nil)
		receive(t, b.waiting, "the backend")
		c := p.call(t, t.Context(), lane, nil)
		waitFor(t, "the second request", func() bool { return p.Balancer().TotalInFlight() == 2 })
		c.leave()
		c.wait(t)
		if n := len(p.events); n != 0 {
			t.Errorf("%d events, want none", n)
		}
	})
}

// Callers who leave say nothing about the backend: however many do, it is chosen
// as before. An answer that was read to its end counts as what it is.
func TestExchange_CallersWhoLeaveDoNotWeighOnTheBackend(t *testing.T) {
	for _, lane := range encodingLanes[:2] {
		for _, readOn := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/read on %v", lane.name, readOn), func(t *testing.T) {
				b := newWaitingBackend(lane, beforeHeader)
				settings := ""
				if !readOn {
					settings = "finish_abandoned_seconds: 0, finish_abandoned_stream_seconds: 0"
				}
				p := newExchangeProxy(t, lane, b, settings)
				for range 20 {
					c := p.call(t, t.Context(), lane, nil)
					goOn := receive(t, b.waiting, "the backend")
					c.leave()
					if readOn {
						close(goOn)
					}
					c.wait(t)
				}
				bal := p.Balancer()
				if !bal.IsBackendHealthy("be") || bal.TotalInFlight() != 0 {
					t.Fatalf("healthy %v, %d in flight", bal.IsBackendHealthy("be"), bal.TotalInFlight())
				}
				// One request on be and two on the other: any penalty on be
				// would outweigh the difference.
				bal.Incr("be")
				bal.Incr("other")
				bal.Incr("other")
				for len(p.events) > 0 {
					<-p.events
				}
				c := p.call(t, t.Context(), lane, map[string]any{"model": "group"})
				close(receive(t, b.waiting, "the backend"))
				c.wait(t)
				if ev := p.only(t); ev.Backend != "be" {
					t.Error("callers who left count as load on the backend")
				}
			})
		}
	}
}

// Hidden reasoning cannot be seen in what came, so the estimate says that it is
// a lower bound.
func TestExchange_ReasoningMakesTheEstimateALowerBound(t *testing.T) {
	plain := encodingLanes[1]
	thinks := plain
	thinks.payload = strings.Replace(plain.payload, `{"content":"ok"}`, `{"content":"ok","reasoning":"hm"}`, 1)
	for _, tc := range []struct {
		name string
		lane encodingLane
		sent map[string]any
		want bool
	}{
		{"none", plain, nil, false},
		{"asked for", plain, map[string]any{"reasoning_effort": "high"}, true},
		{"turned off", plain, map[string]any{"reasoning_effort": "none"}, false},
		{"shown", thinks, nil, true},
	} {
		b := newWaitingBackend(tc.lane, inside)
		p := newExchangeProxy(t, tc.lane, b, "finish_abandoned_stream_seconds: 0")
		c := p.call(t, t.Context(), tc.lane, tc.sent)
		receive(t, b.waiting, "the backend")
		c.leave()
		c.wait(t)
		if ev := p.only(t); ev.EstimateIsLowerBound != tc.want || ev.EstimatedCompletionTokens == 0 {
			t.Errorf("reasoning %s: lower bound %v, want %v (output %d)", tc.name, ev.EstimateIsLowerBound, tc.want, ev.EstimatedCompletionTokens)
		}
	}
}

// Over real connections: the provider is let go when the caller of a stream has
// left for as long as is configured, and the usage arrives when it is not.
func TestExchange_OverRealConnections(t *testing.T) {
	lane := encodingLanes[1]
	for _, readOn := range []bool{false, true} {
		first := make(chan struct{})
		gone := make(chan struct{})
		tr := realBackend(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", lane.contentType)
			_, _ = io.WriteString(w, firstEvent(lane))
			_ = http.NewResponseController(w).Flush()
			if readOn {
				<-first
				_, _ = io.WriteString(w, lane.payload[len(firstEvent(lane)):])
				return
			}
			<-r.Context().Done()
			close(gone)
		})
		settings := "finish_abandoned_stream_seconds: 0"
		if readOn {
			settings = "finish_abandoned_stream_seconds: 30"
		}
		p := newExchangeProxy(t, lane, tr, settings)
		front := httptest.NewServer(p.mux)
		t.Cleanup(front.Close)
		ctx, leave := context.WithCancel(t.Context())
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+lane.path, bytes.NewReader(encodingRequestBody(lane)))
		resp, err := rawClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(resp.Body, make([]byte, len(firstEvent(lane)))); err != nil {
			t.Fatal(err)
		}
		leave()
		_ = resp.Body.Close()
		if readOn {
			waitFor(t, "the caller's leaving to be noticed", func() bool { return p.readOn() == 1 })
			close(first)
		} else {
			receive(t, gone, "the provider to be let go")
		}
		ev := receive(t, p.events, "the event")
		want := map[bool]UsageSource{true: UsageReported, false: UsageEstimated}[readOn]
		if ev.EndReason != EndClientDisconnect || ev.UsageSource != want {
			t.Errorf("read on %v: end %q, usage %s, want %s", readOn, ev.EndReason, ev.UsageSource, want)
		}
	}
}

// The estimate counts the text a model reads, whatever field it is in, and no
// encoded files.
func TestEstimateRequest(t *testing.T) {
	text := strings.Repeat("word ", 1000)
	file := strings.Repeat("QUJD", 50000)
	for _, tc := range []struct {
		name     string
		body     string
		min, max int64
		partial  bool
	}{
		{"message", `{"messages":[{"role":"user","content":"` + text + `"}]}`, 1000, 1020, false},
		{"parts", `{"messages":[{"role":"user","content":[{"type":"text","text":"` + text + `"}]}]}`, 1000, 1030, false},
		{"system", `{"system":"` + text + `"}`, 1000, 1010, false},
		{"tools", `{"tools":[{"name":"t","input_schema":{"properties":{"p":{"description":"` + text + `"}}}}]}`, 1000, 1030, false},
		{"tool result", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"x","content":"` + text + `"}]}]}`, 1000, 1040, false},
		{"text under a file's key", `{"messages":[{"role":"assistant","content":[{"type":"tool_use","input":{"data":"` + text + `"}}]}]}`, 1000, 1040, false},
		{"text that begins like a data URL", `{"prompt":"data: ` + text + `"}`, 1000, 1010, false},
		{"prompt given as tokens", `{"input":[1,2,3,4,5,6,7,8,9,10]}`, 10, 15, false},
		{"image, OpenAI", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + file + `"}}]}]}`, 1600, 1640, false},
		{"image, Anthropic", `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + file + `"}}]}]}`, 1600, 1640, false},
		{"digits and punctuation", `{"prompt":"` + strings.Repeat("12, ", 400) + `"}`, 900, 910, false},
		{"letters that are not ASCII", `{"prompt":"` + strings.Repeat("слово ", 400) + `"}`, 1000, 1010, false},
		{"images, Ollama", `{"messages":[{"role":"user","content":"","images":["` + file + `","` + file + `"]}]}`, 3200, 3220, false},
		{"document", `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","data":"` + file + `"}}]}]}`, 1, 50, true},
	} {
		var body map[string]interface{}
		if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
			t.Fatal(err)
		}
		if e := estimateRequest(body, false); e.prompt < tc.min || e.prompt > tc.max || e.partial != tc.partial {
			t.Errorf("%s: %d tokens (partial %v), want %d to %d (%v)", tc.name, e.prompt, e.partial, tc.min, tc.max, tc.partial)
		}
	}
}

func TestEstimateRequest_OutputAndReasoning(t *testing.T) {
	for _, tc := range []struct {
		body    string
		most    int64
		reasons bool
	}{
		{`{}`, 0, false},
		{`{"max_tokens":100}`, 100, false},
		{`{"max_completion_tokens":100,"n":3}`, 300, false},
		{`{"options":{"num_predict":100},"think":false}`, 100, false},
		{`{"think":true}`, 0, true},
		{`{"think":"high"}`, 0, true},
		{`{"thinking":{"type":"disabled"}}`, 0, false},
		{`{"thinking":{"type":"enabled","budget_tokens":2000}}`, 0, true},
		{`{"thinking":{"type":"adaptive"}}`, 0, true},
		{`{"reasoning":{"effort":"low"}}`, 0, true},
		{`{"reasoning":{"max_tokens":2000}}`, 0, true},
		{`{"output_config":{"effort":"high"}}`, 0, true},
		{`{"chat_template_kwargs":{"enable_thinking":true}}`, 0, true},
		{`{"chat_template_kwargs":{"enable_thinking":false}}`, 0, false},
	} {
		var body map[string]interface{}
		if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
			t.Fatal(err)
		}
		if e := estimateRequest(body, false); e.maxOutput != tc.most || e.reasons != tc.reasons {
			t.Errorf("%s: at most %d, reasons %v; want %d, %v", tc.body, e.maxOutput, e.reasons, tc.most, tc.reasons)
		}
	}
}

// All that a model writes counts as output, and nothing twice.
func TestStreamedOutput(t *testing.T) {
	for _, tc := range []struct {
		name, backendType, line string
		quarters                quarters
		reasoned                bool
	}{
		{"text", "openai", `data: {"choices":[{"delta":{"role":"assistant","content":"four"}}]}`, 4, false},
		{"every choice", "openai", `data: {"choices":[{"delta":{"content":"four"}},{"index":1,"delta":{"content":"four"}}]}`, 8, false},
		{"completions", "openai", `data: {"choices":[{"text":"four"}]}`, 4, false},
		{"tool call", "openai", `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"a\":1}"}}]}}]}`, 23, false},
		{"reasoning under three names", "openai", `data: {"choices":[{"delta":{"reasoning":"four","reasoning_content":"four","reasoning_details":[{"type":"reasoning.text","text":"four"}]}}]}`, 4, true},
		{"encrypted reasoning", "openai", `data: {"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.encrypted","data":"QUJDRA=="}]}}]}`, 0, true},
		{"text", "anthropic", `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"four"}}`, 4, false},
		{"tool call", "anthropic", `data: {"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{\"a\""}}`, 10, false},
		{"thinking", "anthropic", `data: {"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"four"}}`, 4, true},
		{"hidden thinking", "anthropic", `data: {"type":"content_block_start","content_block":{"type":"redacted_thinking","data":"QUJD"}}`, 0, true},
		{"chat", "ollama", `{"message":{"content":"four","thinking":"four"}}`, 8, true},
		{"generate", "ollama", `{"response":"four"}`, 4, false},
		{"tool call", "ollama", `{"message":{"content":"","tool_calls":[1]}}`, 9, false},
	} {
		var p streamParser = makeParser(t, tc.backendType)
		if tc.backendType == "ollama" {
			sse := makeParser(t, "openai")
			p = newOllamaParser("b", "m", time.Now(), sse.metrics, t.Context())
		}
		p.feed([]byte(tc.line + "\n"))
		if got := p.output(); got.text != tc.quarters || got.reasoned != tc.reasoned {
			t.Errorf("%s, %s: %+v, want %d quarters, reasoned %v", tc.backendType, tc.name, got, tc.quarters, tc.reasoned)
		}
	}
}
