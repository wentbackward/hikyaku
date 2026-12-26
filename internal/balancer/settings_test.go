package balancer

import (
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wentbackward/hikyaku/internal/config"
)

// fakeBackends answers for all backends by host; a host or path in down fails.
type fakeBackends struct {
	mu    sync.Mutex
	down  map[string]bool
	calls map[string][]time.Time // by host and path
}

func (f *fakeBackends) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string][]time.Time{}
	}
	f.calls[r.URL.Host+r.URL.Path] = append(f.calls[r.URL.Host+r.URL.Path], time.Now())
	if f.down[r.URL.Host] || f.down[r.URL.Host+r.URL.Path] {
		return nil, errors.New("down")
	}
	running := "vllm:num_requests_running 0\n"
	if r.URL.Host == "b.invalid" {
		running = "vllm:num_requests_running 5\n"
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(running)), Request: r}, nil
}

func (f *fakeBackends) set(target string, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down == nil {
		f.down = map[string]bool{}
	}
	f.down[target] = down
}

// callsTo returns when the target was called, in seconds since start.
func (f *fakeBackends) callsTo(target string, start time.Time) []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]int, 0, len(f.calls[target]))
	for _, at := range f.calls[target] {
		out = append(out, int(at.Sub(start).Seconds()))
	}
	return out
}

func twoBackends(t *testing.T, group string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(`
server: {allow_plaintext: true}
backends:
  - {id: a, type: openai, base_url: "http://a.invalid/v1/", group: g}
  - {id: b, type: openai, base_url: "http://b.invalid/v1/", group: g}
groups:
  g: {` + group + `}
`))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func selected(t *testing.T, b *Balancer, key string) string {
	t.Helper()
	st, err := b.Select("g", key, nil)
	if err != nil {
		t.Fatal(err)
	}
	return st.ID
}

// A backend that comes back gets no new session for ramp_up_seconds, however
// it is watched, while its own sessions go on.
func TestRampUp_AfterARecoverySeenByAnyCheck(t *testing.T) {
	recovery := `recovery: {retry_delay_seconds: 1, ramp_up_seconds: 100}`
	for name, group := range map[string]string{
		"health check":   `health_check: {interval_seconds: 10}, monitoring: {` + recovery + `}`,
		"metrics scrape": `metrics_scrape: {enabled: "true", interval_seconds: 10}, monitoring: {` + recovery + `}`,
		"alive check": `health_check: {enabled: "false"}, monitoring: {` + recovery + `,
    alive: {interval_seconds: 10, probes: [{type: http_get}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := &fakeBackends{}
				b := New(twoBackends(t, group), WithTransport(rt))
				defer b.Stop()
				at := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
				at(time.Second)
				a := b.groups["g"].States["a"]
				if a.IsRampingUp() {
					t.Fatal("ramps up at the start, without a recovery")
				}
				rt.set("a.invalid", true)
				at(time.Minute)
				if a.IsHealthy() {
					t.Fatal("still healthy")
				}
				rt.set("a.invalid", false)
				b.groups["g"].States["b"].InFlight.Add(5) // a is the less loaded one
				at(50 * time.Second)
				if !a.IsHealthy() {
					t.Fatal("did not recover")
				}
				if got := selected(t, b, "new"); got != "b" {
					t.Errorf("a new session went to %s, which has just recovered", got)
				}
				at(100 * time.Second)
				if got := selected(t, b, "newer"); got != "a" {
					t.Errorf("after the ramp-up a new session went to %s", got)
				}
			})
		})
	}
}

// A request that succeeds on an unhealthy backend is a recovery too. When no
// other backend can take a session, the one that ramps up keeps it.
func TestRampUp_AfterARequestAndWithoutAlternative(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New(twoBackends(t, `health_check: {interval_seconds: 3000}, monitoring: {recovery: {ramp_up_seconds: 100}}`), WithTransport(&fakeBackends{}))
		defer b.Stop()
		synctest.Wait()
		states := b.groups["g"].States
		states["a"].RecordFailure(3, 3)
		b.CompleteAndDecr("a", true, false, 0)
		if !states["a"].IsHealthy() || !states["a"].IsRampingUp() {
			t.Error("a does not ramp up")
		}
		states["b"].RecordFailure(3, 3)
		b.CompleteAndDecr("b", true, false, 0)
		first := selected(t, b, "session")
		states[first].InFlight.Add(5)
		if got := selected(t, b, "session"); got != first {
			t.Errorf("the session moved from %s to %s", first, got)
		}
	})
}

// least_loaded trusts scraped metrics for stale_threshold_seconds.
func TestStaleThreshold_LeastLoaded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New(twoBackends(t, `strategy: least_loaded, health_check: {enabled: "false"}, metrics_scrape: {stale_threshold_seconds: 100}`))
		defer b.Stop()
		states := b.groups["g"].States
		states["a"].UpdateMetrics(true, 9, 0, 0)
		states["b"].InFlight.Add(1)
		time.Sleep(90 * time.Second)
		if got := selected(t, b, ""); got != "b" {
			t.Errorf("after 90 s: %s, want b: a has 9 requests", got)
		}
		time.Sleep(20 * time.Second)
		if got := selected(t, b, ""); got != "a" {
			t.Errorf("after 110 s: %s, want a: its metrics are too old", got)
		}
	})
}

// Metrics that come up later are read at interval_seconds, as those that are
// there from the start.
func TestScrapeInterval_AfterARetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeBackends{}
		rt.set("a.invalid/metrics", true)
		b := New(twoBackends(t, `metrics_scrape: {enabled: auto, interval_seconds: 50}`), WithTransport(rt))
		defer b.Stop()
		time.Sleep(130 * time.Second) // the first retry is after 120 s
		rt.set("a.invalid/metrics", false)
		start := time.Now()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		calls := rt.callsTo("a.invalid/metrics", start)
		for i := 1; i < len(calls); i++ {
			if gap := calls[i] - calls[i-1]; calls[i-1] >= 0 && gap != 0 && gap != 50 {
				t.Errorf("read at %v s, want every 50 s", calls)
				break
			}
		}
		if len(calls) < 5 {
			t.Errorf("read at %v s", calls)
		}
		if n := len(rt.callsTo("b.invalid/v1//metrics", start)) + len(rt.callsTo("b.invalid/v1/metrics", start)); n != 0 {
			t.Errorf("the first read went to another path than the later ones, %d times", n)
		}
	})
}

// single and round_robin take the backends in the order of the configuration.
func TestStrategies_FollowTheOrderOfTheBackends(t *testing.T) {
	for strategy, want := range map[string]string{"single": "aaaaaaaa", "round_robin": "abababab"} {
		b := New(twoBackends(t, `strategy: `+strategy+`, health_check: {enabled: "false"}`))
		var got strings.Builder
		for range want {
			got.WriteString(selected(t, b, ""))
		}
		b.Stop()
		if got.String() != want {
			t.Errorf("%s took %s, want %s", strategy, got.String(), want)
		}
	}
}

// Failures count against a backend for the flow_tracking window, and no longer.
func TestFlowTracking_ForgetsWhatIsOlderThanTheWindow(t *testing.T) {
	for name, tc := range map[string]struct {
		flow   string
		window time.Duration
	}{
		"fixed":      {`flow_tracking: {window_mode: fixed, window_fixed_seconds: 60}`, time.Minute},
		"multiplier": {`flow_tracking: {window_multiplier: 0.5}`, 150 * time.Second}, // of the backend's 300 s
		"default":    {``, 10 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := New(twoBackends(t, `strategy: least_loaded, health_check: {enabled: "false"}, monitoring: {`+tc.flow+`}`))
				defer b.Stop()
				for _, st := range b.groups["g"].States {
					st.InFlight.Add(1)
				}
				b.groups["g"].States["b"].InFlight.Add(1)
				b.Dispatch("a")
				b.Complete("a", false, false, 0)

				time.Sleep(tc.window * 9 / 10)
				if got := selected(t, b, ""); got != "b" {
					t.Errorf("within the window: %s, want b: a failed", got)
				}
				time.Sleep(tc.window * 2 / 10)
				if got := selected(t, b, ""); got != "a" {
					t.Errorf("after the window: %s, want a, which has less load", got)
				}
			})
		})
	}
}

// Metrics that cannot be read at the start are tried again startup_retries
// times, startup_backoff_seconds apart, then every retry_interval_seconds.
func TestStartupRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeBackends{}
		rt.set("a.invalid/metrics", true)
		start := time.Now()
		b := New(twoBackends(t, `metrics_scrape: {enabled: auto}, monitoring: {metrics: {startup_retries: 2, startup_backoff_seconds: 7, retry_interval_seconds: 100}}`), WithTransport(rt))
		defer b.Stop()
		time.Sleep(220 * time.Second)
		synctest.Wait()
		if got, want := rt.callsTo("a.invalid/metrics", start), []int{0, 7, 14, 114, 214}; !slices.Equal(got, want) {
			t.Errorf("tried at %v s, want %v", got, want)
		}
	})
}

// Alive checks have their own unhealthy_after; without it that of health_check
// counts.
func TestAliveUnhealthyAfter(t *testing.T) {
	for own, want := range map[string]int{"unhealthy_after: 2,": 2, "": 4} {
		synctest.Test(t, func(t *testing.T) {
			rt := &fakeBackends{}
			rt.set("a.invalid", true)
			b := New(twoBackends(t, `health_check: {enabled: "false", unhealthy_after: 4}, monitoring: {alive: {`+own+` interval_seconds: 10, probes: [{type: http_get}]}}`), WithTransport(rt))
			defer b.Stop()
			for failed := 1; failed <= want; failed++ {
				synctest.Wait()
				if healthy := b.IsBackendHealthy("a"); healthy != (failed < want) {
					t.Errorf("%q: healthy = %v after %d failed checks", own, healthy, failed)
				}
				time.Sleep(10 * time.Second)
			}
		})
	}
}

// The window is all that flow_tracking changes: while everything that happened
// is inside it, the load score is the one computed from the counts since the
// start, also with requests that are still open.
func TestFlowTracking_ScoreInsideTheWindowIsUnchanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rnd := rand.New(rand.NewPCG(1, 2))
		st := NewBackendState("a", "http://a.invalid", 2, 600)
		var sent, completed, success, timeout int
		for range 500 { // 500 s of a window of 600 s
			time.Sleep(time.Second)
			switch n := rnd.IntN(10); {
			case n < 5 || sent == completed:
				st.InFlight.Add(1)
				st.Flow.Dispatch()
				sent++
			case n == 5: // never sent after all
				st.InFlight.Add(-1)
				st.Flow.Withdraw()
				sent--
			default:
				ok, timedOut := n > 7, n == 7
				st.InFlight.Add(-1)
				st.Flow.Complete(ok, timedOut, 0)
				completed++
				if ok {
					success++
				}
				if timedOut {
					timeout++
				}
			}

			successRate, timeoutRate := 1.0, 0.0
			if completed > 0 {
				successRate = float64(success) / float64(completed)
			}
			if sent > 0 {
				timeoutRate = float64(timeout) / float64(sent)
			}
			open := float64(sent - completed)
			want := (open*(1+(1-successRate)*2)*(1+timeoutRate*3) + open*3) / 2
			if got := loadScore(st, time.Minute); math.Abs(got-want) > 1e-9 {
				t.Fatalf("%d sent, %d completed, %d ok, %d timeouts: score %v, want %v", sent, completed, success, timeout, got, want)
			}
		}
	})
}

// Numbers of seconds that a time.Duration cannot hold mean "never". They
// neither panic nor come out negative, and requests are still counted.
func TestHugeSeconds(t *testing.T) {
	const huge = "9223372036854775807"
	for _, metricsDown := range []bool{false, true} { // down: scraping starts after a retry
		synctest.Test(t, func(t *testing.T) {
			rt := &fakeBackends{}
			rt.set("a.invalid/metrics", metricsDown)
			rt.set("b.invalid/metrics", metricsDown)
			b := New(twoBackends(t, `strategy: least_loaded, metrics_scrape: {enabled: auto, interval_seconds: `+huge+`, stale_threshold_seconds: `+huge+`},
    monitoring: {metrics: {startup_retries: 1, startup_backoff_seconds: 5}, recovery: {retry_delay_seconds: `+huge+`, ramp_up_seconds: `+huge+`},
      flow_tracking: {window_mode: fixed, window_fixed_seconds: `+huge+`}}`), WithTransport(rt),
				WithPanicCount(func(where string) { t.Errorf("a panic in %s", where) }))
			defer b.Stop()
			rt.set("a.invalid/metrics", false)
			rt.set("b.invalid/metrics", false)
			time.Sleep(time.Hour)
			synctest.Wait()

			b.Dispatch("a")
			b.Complete("a", true, false, 0)
			if got := b.groups["g"].States["a"].Flow.GetStats().Completed; got != 1 {
				t.Errorf("%d requests counted, want 1", got)
			}
			if got := selected(t, b, ""); got != "a" {
				t.Errorf("selected %s: the metrics, by which b has more load, count as stale", got)
			}
		})
	}
}
