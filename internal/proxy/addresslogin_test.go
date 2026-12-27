package proxy

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/logger"
)

// backendAt is an outbound transport without a network: it answers for every
// host, or finds none.
type backendAt struct{ down bool }

func (b backendAt) NewTransport(*config.Config) http.RoundTripper { return b }

func (b backendAt) RoundTrip(req *http.Request) (*http.Response, error) {
	if b.down {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: req.URL.Hostname(), IsNotFound: true}}
	}
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{}`)), ContentLength: 2, Request: req,
	}, nil
}

// A base_url can hold a login, also one that a "/", "?", "#" or "%" makes part of
// another piece of the address, the host included. No answer and no log line has
// any of it, at any level, whether the backend answers or not.
func TestNoAnswerOrLogHasTheLoginOfABaseURL(t *testing.T) {
	const chat = `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	lanes := []struct{ backendType, method, path, body string }{
		{"openai", http.MethodPost, "/v1/chat/completions", chat},
		{"anthropic", http.MethodPost, "/v1/messages", chat},
		{"ollama", http.MethodPost, "/api/chat", chat},
		{"ollama", http.MethodGet, "/api/tags", ""},
	}
	for _, login := range []struct{ name, text string }{
		{"user and password", "SECRETUSER:SECRETPASS"},
		{"token", "SECRETTOKEN"},
		{"token with a slash", "SECRET/SECRETREST"},
		{"password with a slash", "SECRETUSER:12/SECRETREST"},
		{"password with a slash, no port", "SECRETUSER:SECRETPASS/SECRETREST"},
		{"token with a question mark", "SECRET?SECRETREST"},
		{"token with a hash", "SECRET#SECRETREST"},
		{"password with a percent sign", "SECRETUSER:SECRET%zz"},
	} {
		for _, lane := range lanes {
			for _, down := range []bool{false, true} {
				for _, level := range []string{"0", "1", "2", "3", "4"} {
					t.Run(fmt.Sprintf("%s %s down=%v level=%s", login.name, lane.path, down, level), func(t *testing.T) {
						t.Cleanup(logger.Reload)
						t.Setenv("LOG_LEVEL", level)
						logger.Reload()
						logged := captureLog(t)
						base := "http://" + login.text + "@h.example/v1"
						s := newLoginServer(t, fmt.Sprintf(`
server: {allow_plaintext: true}
backends: [{id: be, type: %s, base_url: %q}]
routes: [{virtual_model: m, backend: be}]
`, lane.backendType, base), WithTransportFactory(backendAt{down: down}))
						mux := http.NewServeMux()
						s.RegisterRoutes(mux)
						rec := httptest.NewRecorder()
						mux.ServeHTTP(rec, httptest.NewRequest(lane.method, lane.path, strings.NewReader(lane.body)))

						if got := rec.Body.String() + fmt.Sprint(rec.Header()); strings.Contains(strings.ToUpper(got), "SECRET") {
							t.Errorf("the answer has a part of the login: %s", got)
						}
						if got := logged.String(); strings.Contains(strings.ToUpper(got), "SECRET") {
							t.Errorf("the log has a part of the login:\n%s", got)
						}
						_, err := url.Parse(base)
						want := map[bool]int{false: http.StatusOK, true: http.StatusBadGateway}[down]
						if err != nil {
							want = http.StatusInternalServerError
						}
						if rec.Code != want {
							t.Fatalf("status %d, want %d: %s", rec.Code, want, rec.Body)
						}
						if want == http.StatusBadGateway && !strings.Contains(rec.Body.String(), "no such host") {
							t.Errorf("the answer does not say what was wrong: %s", rec.Body)
						}
						if line := lane.method + " " + lane.path + " "; err == nil && level != "0" && lane.body != "" && !strings.Contains(logged.String(), line) {
							t.Errorf("no request line with the caller's path %q:\n%s", lane.path, logged)
						}
					})
				}
			}
		}
	}
}

// The checks of a group's backends say that one is down, not where it is.
func TestNoLogOfAHealthCheckHasTheLoginOfABaseURL(t *testing.T) {
	for _, login := range []string{"SECRETUSER:SECRETPASS", "SECRETTOKEN", "SECRET/SECRETREST"} {
		for _, checks := range []string{
			"health_check: {unhealthy_after: 1}",
			"metrics_scrape: {enabled: \"true\"}, health_check: {unhealthy_after: 1}",
			"monitoring: {alive: {unhealthy_after: 1, probes: [{type: http_get, path: /up}]}}",
		} {
			t.Run(login+" "+checks, func(t *testing.T) {
				t.Cleanup(logger.Reload)
				t.Setenv("LOG_LEVEL", "4")
				logger.Reload()
				logged := captureLog(t)
				newLoginServer(t, fmt.Sprintf(`
server: {allow_plaintext: true}
backends: [{id: be, type: openai, base_url: "http://%s@h.example/v1", group: g}]
groups: {g: {%s}}
routes: [{virtual_model: m, backend_group: g}]
`, login, checks), WithTransportFactory(backendAt{down: true}))
				for deadline := time.Now().Add(10 * time.Second); !strings.Contains(logged.String(), " UNHEALTHY "); time.Sleep(5 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatalf("the backend was not reported as unhealthy:\n%s", logged)
					}
				}
				if strings.Contains(strings.ToUpper(logged.String()), "SECRET") {
					t.Errorf("the log has a part of the login:\n%s", logged)
				}
			})
		}
	}
}
