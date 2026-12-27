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
	if req.URL.Scheme != "http" { // refused before it connects
		return new(http.Transport).RoundTrip(req)
	}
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
	for _, login := range []struct{ name, base string }{
		{"user and password", "http://SECRETUSER:SECRETPASS@h.example/v1"},
		{"token", "http://SECRETTOKEN@h.example/v1"},
		{"token with a slash", "http://SECRET/SECRETREST@h.example/v1"},
		{"password with a slash", "http://SECRETUSER:12/SECRETREST@h.example/v1"},
		{"password with a slash, no port", "http://SECRETUSER:SECRETPASS/SECRETREST@h.example/v1"},
		{"token with a question mark", "http://SECRET?SECRETREST@h.example/v1"},
		{"token with a hash", "http://SECRET#SECRETREST@h.example/v1"},
		{"password with a percent sign", "http://SECRETUSER:SECRET%zz@h.example/v1"},
		{"user and password, no scheme", "SECRETUSER:SECRETPASS@h.example/v1"},
		{"password with a slash, no scheme", "SECRETUSER:12/SECRETREST@h.example/v1"},
		{"token as a user, no scheme", "SECRETTOKEN:@h.example/v1"},
		{"token, no scheme", "SECRETTOKEN@h.example/v1"},
	} {
		for _, lane := range lanes {
			for _, down := range []bool{false, true} {
				for _, level := range []string{"0", "1", "2", "3", "4"} {
					t.Run(fmt.Sprintf("%s %s down=%v level=%s", login.name, lane.path, down, level), func(t *testing.T) {
						t.Cleanup(logger.Reload)
						t.Setenv("LOG_LEVEL", level)
						logger.Reload()
						logged := captureLog(t)
						s := newLoginServer(t, fmt.Sprintf(`
server: {allow_plaintext: true}
backends: [{id: be, type: %s, base_url: %q}]
routes: [{virtual_model: m, backend: be}]
`, lane.backendType, login.base), WithTransportFactory(backendAt{down: down}))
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
						_, err := url.Parse(login.base)
						want, says := http.StatusOK, ""
						switch {
						case err != nil:
							want = http.StatusInternalServerError
						case !strings.HasPrefix(login.base, "http://"):
							want, says = http.StatusBadGateway, "unsupported_protocol_scheme"
						case down:
							want, says = http.StatusBadGateway, "no such host"
						}
						if rec.Code != want {
							t.Fatalf("status %d, want %d: %s", rec.Code, want, rec.Body)
						}
						if !strings.Contains(rec.Body.String(), says) {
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
	for _, base := range []string{
		"http://SECRETUSER:SECRETPASS@h.example/v1", "http://SECRETTOKEN@h.example/v1", "http://SECRET/SECRETREST@h.example/v1",
		"SECRETUSER:SECRETPASS@h.example/v1",
	} {
		for _, checks := range []string{
			"health_check: {unhealthy_after: 1}",
			"metrics_scrape: {enabled: \"true\"}, health_check: {unhealthy_after: 1}",
			"monitoring: {alive: {unhealthy_after: 1, probes: [{type: http_get, path: /up}]}}",
		} {
			t.Run(base+" "+checks, func(t *testing.T) {
				t.Cleanup(logger.Reload)
				t.Setenv("LOG_LEVEL", "4")
				logger.Reload()
				logged := captureLog(t)
				newLoginServer(t, fmt.Sprintf(`
server: {allow_plaintext: true}
backends: [{id: be, type: openai, base_url: %q, group: g}]
groups: {g: {%s}}
routes: [{virtual_model: m, backend_group: g}]
`, base, checks), WithTransportFactory(backendAt{down: true}))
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
