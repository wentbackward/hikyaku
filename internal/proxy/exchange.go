package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// A caller who leaves does not end its request at once. The providers report the
// usage at the end of an answer, so an answer that is closed early was paid for
// and never counted, and a caller could have every stream for nothing by leaving
// just before its end. The answer is therefore read on for a while
// (finish_abandoned_seconds, finish_abandoned_stream_seconds), and what is not
// read to its end is estimated.
//
// Reading on costs the backend work for nobody, so it has limits: the time, a
// share of the backend's max_concurrency, and a number for the whole process.
// Past these the request whose caller left first is cut off.

// maxAbandoned is the most requests that are read on at a time.
const maxAbandoned = 64

// abandonedRequests are the requests that are read on, the one whose caller left
// first at the front.
type abandonedRequests struct {
	mu     sync.Mutex
	open   []*exchange
	closed bool
}

// add takes x in and cuts off what is then too much.
func (a *abandonedRequests) add(x *exchange) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.open = append(a.open, x)
	if a.closed {
		a.cutFirst(func(*exchange) bool { return true }, 0)
		return
	}
	if x.maxAbandoned >= 0 {
		a.cutFirst(func(o *exchange) bool { return o.ev.Backend == x.ev.Backend }, x.maxAbandoned)
	}
	a.cutFirst(func(*exchange) bool { return true }, maxAbandoned)
}

// cutFirst cuts off the first of those that match until only keep are left.
func (a *abandonedRequests) cutFirst(match func(*exchange) bool, keep int) {
	n := 0
	for _, x := range a.open {
		if match(x) {
			n++
		}
	}
	a.open = slices.DeleteFunc(a.open, func(x *exchange) bool {
		if n <= keep || !match(x) {
			return false
		}
		n--
		x.cancel(errAbandoned)
		return true
	})
}

func (a *abandonedRequests) remove(x *exchange) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.open = slices.DeleteFunc(a.open, func(o *exchange) bool { return o == x })
}

// EndAbandoned cuts off every request whose caller has left, and from now on
// each at the moment its caller leaves. Call it when the listener shuts down
// (http.Server.RegisterOnShutdown), which otherwise waits for answers that
// nobody gets. Their usage is estimated and reported before the shutdown ends.
func (s *Server) EndAbandoned() {
	a := &s.abandoned
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	a.cutFirst(func(*exchange) bool { return true }, 0)
}

// errAbandoned is why a request ends whose caller left and which is not read on.
var errAbandoned = abandonedError{}

type abandonedError struct{}

func (abandonedError) Error() string {
	return "the caller left, and the answer is not read to its end"
}
func (e abandonedError) SafeError() string { return e.Error() }

// exchange is one request to a backend from the moment it is sent: whether its
// caller is still there, how long it is read on if not, and its one UsageEvent.
type exchange struct {
	s      *Server
	caller context.Context
	// ctx is the request's context towards the backend. It outlives the caller
	// and ends with cancel.
	ctx    context.Context
	cancel context.CancelCauseFunc

	ev       UsageEvent // what is known before the answer
	t0       time.Time
	estimate requestEstimate

	finish, finishStream time.Duration
	maxAbandoned         int // the most requests to this backend that are read on; below 0: no limit

	asked, connected atomic.Bool // what the transport says about its connection

	mu        sync.Mutex
	stream    bool      // the answer is asked for as a stream, or is one
	header    bool      // the backend has answered
	left      EndReason // how the caller left; "" while it is there
	leftAt    time.Time
	timer     *time.Timer
	closed    bool
	stopWatch func() bool

	// For the request's own goroutine only:
	missed   bool     // a part of the answer did not reach the caller
	read     quarters // what was read of an answer in one piece that broke off
	reported bool
}

// start watches for the caller to leave. close must be called.
func (x *exchange) start() {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(x.caller))
	x.cancel = cancel
	x.ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { x.asked.Store(true); x.s.tracedTransport.Store(true) },
		GotConn: func(httptrace.GotConnInfo) { x.connected.Store(true) },
	})
	x.stopWatch = context.AfterFunc(x.caller, x.callerLeft)
}

func (x *exchange) close() {
	x.stopWatch()
	x.mu.Lock()
	x.closed = true
	if x.timer != nil {
		x.timer.Stop()
	}
	x.mu.Unlock()
	x.s.abandoned.remove(x)
	x.cancel(nil)
}

// sent reports whether the request had a connection to the backend, so that the
// backend may have begun to work: how much of it was written is not known. A
// transport that does not report its connections gets the
// benefit of no doubt.
func (x *exchange) sent() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.header || x.connected.Load() || !x.asked.Load() && !x.s.tracedTransport.Load()
}

// callerLeft notes that the caller is gone and decides how long the answer is
// read on. The request's own end is obeyed at once when it is not the caller's
// connection that ended it: a deadline, or a cause that an embedder gave.
func (x *exchange) callerLeft() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed || x.left != "" {
		return
	}
	x.left, x.leftAt = EndClientGoneBeforeAnswer, time.Now()
	if x.header {
		x.left = EndClientDisconnect
	}
	if cause := context.Cause(x.caller); cause != nil && !errors.Is(cause, context.Canceled) {
		x.cancel(cause)
		return
	}
	limit := x.limit()
	if limit <= 0 {
		x.cancel(errAbandoned)
		return
	}
	x.timer = time.AfterFunc(limit, func() { x.cancel(errAbandoned) })
	x.s.abandoned.add(x)
}

// limit is how long the answer is read on. x.mu is held.
func (x *exchange) limit() time.Duration {
	if x.stream {
		return x.finishStream
	}
	return x.finish
}

// callerGone reports how the caller left, "" while it is there.
func (x *exchange) callerGone() EndReason {
	if x.caller.Err() != nil {
		x.callerLeft() // which may not have been told yet
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.left
}

// answered notes the backend's response header.
func (x *exchange) answered(status int) {
	x.callerGone() // first, so that a caller who left before is known to have
	x.mu.Lock()
	defer x.mu.Unlock()
	x.header = true
	x.ev.Status = status
}

// isStream notes that the answer is a stream, also when none was asked for.
func (x *exchange) isStream() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.stream {
		return
	}
	x.stream = true
	if x.timer != nil {
		x.timer.Reset(x.limit() - time.Since(x.leftAt))
	}
}

// cut reports whether the proxy ended the request, not the backend.
func (x *exchange) cut() bool { return x.ctx.Err() != nil }

// endOfError is how a request ended for which err is all there is.
func (x *exchange) endOfError(err error) EndReason {
	left := x.callerGone()
	var tooLarge *responseTooLargeError
	switch {
	case errors.As(err, &tooLarge):
		return EndResponseTooLarge
	case left != "":
		return left
	}
	return errorEndReason(err)
}

// unreadOutput estimates the output of an answer in one piece that was not read
// to its end, or not at all. If the proxy gave it up it may have been as long as
// the request allows. If the backend broke off, it is what came. Nothing is
// assumed of a stream that never began.
func (x *exchange) unreadOutput(end EndReason) (tokens int64, partial bool) {
	x.mu.Lock()
	noStream := x.stream && !x.header
	x.mu.Unlock()
	most := x.estimate.maxOutput
	switch {
	case x.estimate.noOutput:
		return 0, false
	case noStream:
		return 0, true
	case x.cut() || end == EndResponseTooLarge || end == EndUndecodable:
		return most, most == 0
	}
	tokens = x.read.tokens()
	if most > 0 {
		tokens = min(tokens, most)
	}
	return tokens, true
}

// answerUsage is what an answer said about its usage.
type answerUsage struct {
	counts      usageCounts
	model       string // UsageEvent.AnsweredModel
	streamed    bool
	loopChannel string
	// whole: the answer was read to its end, so what it did not report is not
	// estimated. Otherwise output is the estimate, and partial says that the
	// true figure is probably higher.
	whole   bool
	output  int64
	partial bool
}

// report delivers the request's UsageEvent. It returns false if the observer did
// not take it.
func (x *exchange) report(end EndReason, u answerUsage) bool {
	x.reported = true
	c, ev := u.counts, x.ev
	ev.EndReason, ev.LoopChannel = end, u.loopChannel
	ev.AnsweredModel, ev.Streamed, ev.Duration = u.model, u.streamed, time.Since(x.t0)
	ev.PromptTokens, ev.CompletionTokens = c.prompt, c.completion
	ev.CacheReadTokens, ev.CacheWriteTokens = c.cacheRead, c.cacheWrite
	ev.CacheWrite5mTokens, ev.CacheWrite1hTokens = c.cacheWrite5m, c.cacheWrite1h
	ev.ReasoningTokens, ev.WebSearchRequests = c.reasoning, c.webSearch

	noInput := c.prompt+c.cacheRead+c.cacheWrite == 0
	noOutput := c.completion == 0 && !x.estimate.noOutput
	served := ev.Status == http.StatusOK || ev.Status == 0 // not an error, for which nothing is due
	switch {
	case !u.whole && served && (noInput || noOutput):
		ev.UsageSource = UsageEstimated
		if noInput {
			ev.EstimatedPromptTokens = x.estimate.prompt
			ev.EstimateIsLowerBound = x.estimate.partial
		}
		if noOutput {
			ev.EstimatedCompletionTokens = u.output
			ev.EstimateIsLowerBound = ev.EstimateIsLowerBound || u.partial
		}
	case c.hasCounts():
		ev.UsageSource = UsageReported
	default:
		ev.UsageSource = UsageNone
	}
	return x.s.emitUsage(ev)
}

// reportError reports a request that ended without an answer to pass on, unless
// it was reported or nothing was sent.
func (x *exchange) reportError(end EndReason) {
	if x.reported || !x.sent() {
		return
	}
	output, partial := x.unreadOutput(end)
	x.report(end, answerUsage{output: output, partial: partial})
}

// callerWriter writes to the caller for as long as it is there. After that, what
// the backend still sends is read for its usage and dropped here.
type callerWriter struct {
	http.ResponseWriter
	x *exchange
}

func (w callerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w callerWriter) Write(p []byte) (int, error) {
	if w.x.callerGone() != "" {
		w.x.missed = true
		return len(p), nil
	}
	n, err := w.ResponseWriter.Write(p)
	if err == nil || errors.Is(err, http.ErrBodyNotAllowed) || errors.Is(err, http.ErrContentLength) {
		return n, err
	}
	w.x.callerLeft()
	w.x.missed = true
	return len(p), nil
}

func (w callerWriter) FlushError() error {
	if w.x.callerGone() != "" {
		return nil
	}
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err == nil || errors.Is(err, http.ErrNotSupported) {
		return err
	}
	w.x.callerLeft()
	w.x.missed = true
	return nil
}
