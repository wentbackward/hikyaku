package balancer

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wentbackward/hikyaku/internal/config"
)

// flakyTransport panics while broken, and otherwise answers 200.
type flakyTransport struct {
	broken atomic.Bool
	calls  atomic.Int64
}

func (f *flakyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls.Add(1)
	if f.broken.Load() {
		panic("PANIC-TEXT")
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("vllm:num_requests_running 1\n")), Request: r}, nil
}

// monitorModes are the ways a backend is watched, by group settings.
var monitorModes = map[string]string{
	"health check":   `health_check: {interval_seconds: 10}`,
	"metrics scrape": `metrics_scrape: {enabled: "true", interval_seconds: 10}`,
	"alive check": `health_check: {enabled: "false"}
    monitoring: {alive: {enabled: "true", interval_seconds: 10, probes: [{type: http_get, path: /health}]}}`,
}

func monitorConfig(t *testing.T, group string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(`
server: {allow_plaintext: true}
backends:
  - {id: be, type: openai, base_url: "http://upstream.invalid", group: g}
groups:
  g:
    ` + group + `
routes:
  - {virtual_model: m, backend_group: g}
`))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// A panic in a monitor of a backend does not end the process, nor the
// monitoring: it goes on, at a pace, and sees the backend again.
func TestContain_MonitorGoesOnAfterAPanic(t *testing.T) {
	for name, group := range monitorModes {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&buf)
			defer log.SetOutput(prev)

			synctest.Test(t, func(t *testing.T) {
				rt := &flakyTransport{}
				b := New(monitorConfig(t, group), WithTransport(rt))
				time.Sleep(time.Second)
				synctest.Wait()

				rt.broken.Store(true)
				before := rt.calls.Load()
				time.Sleep(10 * time.Minute)
				synctest.Wait()
				if n := rt.calls.Load() - before; n < 2 || n > 200 {
					t.Errorf("%d probes in ten minutes of panics; want it to go on, and not to spin", n)
				}

				rt.broken.Store(false)
				st := b.groups["g"].States["be"]
				st.RecordFailure(3, 3)
				time.Sleep(2 * time.Minute)
				synctest.Wait()
				if !st.IsHealthy() {
					t.Error("the backend is not probed any more")
				}
				b.Stop()
			})
			if strings.Contains(buf.String(), "PANIC-TEXT") || !strings.Contains(buf.String(), "contain_test.go:") {
				t.Errorf("the log must name where the code panicked, without the panic's text:\n%s", buf.String())
			}
		})
	}
}

// Stop returns while a monitor waits to start again after a panic.
func TestContain_StopWhileAMonitorWaitsToRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &flakyTransport{}
		rt.broken.Store(true)
		b := New(monitorConfig(t, monitorModes["health check"]), WithTransport(rt))
		synctest.Wait()
		start := time.Now()
		b.Stop()
		if d := time.Since(start); d != 0 {
			t.Errorf("Stop took %s", d)
		}
		time.Sleep(time.Minute) // http.Client's own timer for the probe that panicked
	})
}

// time.NewTicker panics for an interval below zero.
func TestNew_IntervalBelowZeroIsTheDefault(t *testing.T) {
	for name, group := range monitorModes {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := &flakyTransport{}
				b := New(monitorConfig(t, strings.ReplaceAll(group, "interval_seconds: 10", "interval_seconds: -1")), WithTransport(rt))
				defer b.Stop()
				time.Sleep(3 * time.Minute)
				synctest.Wait()
				if n := rt.calls.Load(); n < 3 || n > 50 {
					t.Errorf("%d probes in three minutes", n)
				}
			})
		})
	}
}
