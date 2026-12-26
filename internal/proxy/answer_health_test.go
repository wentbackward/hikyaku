package proxy

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// answerServer proxies route m to a group whose backends, a and b, answer with
// the status that is set. No probe runs: only the answers count.
func answerServer(t *testing.T, login bool, group string) (s *Server, status *atomic.Int64, a, b *loginUpstream) {
	t.Helper()
	status = &atomic.Int64{}
	reply := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(`{}`))
	}
	a, b = newLoginUpstream(t, reply), newLoginUpstream(t, reply)
	auth := "api_key: k"
	if login {
		auth = "forward_caller_authorization: true"
	}
	s = newLoginServer(t, fmt.Sprintf(`
server: {allow_plaintext: true}
backends:
  - {id: a, type: anthropic, base_url: %q, group: g, %s}
  - {id: b, type: anthropic, base_url: %q, group: g, %s}
groups:
  g: {health_check: {enabled: "false"}, %s}
routes:
  - {virtual_model: m, backend_group: g}
`, a.URL, auth, b.URL, auth, group))
	return s, status, a, b
}

// Three failures in a row evict a backend. What the caller did wrong is none,
// streamed or not; nor is it a success that hides the backend's failures.
func TestAnswerHealth_CallersOwnErrors(t *testing.T) {
	for _, tc := range []struct {
		login     bool
		ownErrors []int
		failures  []int
	}{
		{true, []int{400, 401, 403, 404, 413, 422, 429}, []int{500, 502, 503, 529}},
		{false, []int{400, 413, 422}, []int{401, 403, 404, 429, 500, 529}},
	} {
		for _, stream := range []bool{false, true} {
			body := strings.Replace(loginBody, "{", fmt.Sprintf(`{"stream":%t,`, stream), 1)
			// run sends one request per status and reports whether a is still healthy.
			run := func(statuses ...int) bool {
				s, status, a, _ := answerServer(t, tc.login, "strategy: single")
				for _, code := range statuses {
					status.Store(int64(code))
					if rec := serveLogin(s, "/v1/messages", body, loginOnly()); rec.Code != code {
						t.Fatalf("the caller got %d, want %d", rec.Code, code)
					}
				}
				if n := len(a.seen()); n != len(statuses) {
					t.Fatalf("a got %d requests of %d", n, len(statuses))
				}
				return s.Balancer().IsBackendHealthy("a")
			}
			for _, code := range tc.ownErrors {
				if !run(code, code, code) {
					t.Errorf("login %t, stream %t: three %d evicted the backend", tc.login, stream, code)
				}
				if run(500, 500, code, 500) {
					t.Errorf("login %t, stream %t: a %d hid three failures", tc.login, stream, code)
				}
			}
			for _, code := range tc.failures {
				if run(code, code, code) {
					t.Errorf("login %t, stream %t: three %d did not count", tc.login, stream, code)
				}
			}
		}
	}
}

// failover_on_status_codes moves a session and keeps others off the backend for
// some seconds. For an answer to one caller's own login it does neither; with
// the backend's own key a listed status always does, a caller's error too.
func TestAnswerHealth_FailoverCodes(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusTooManyRequests} {
		for _, login := range []bool{true, false} {
			s, status, a, b := answerServer(t, login, fmt.Sprintf(`strategy: sticky_least_loaded, affinity: {key: first_user_message}, failover_on_status_codes: [%d]`, code))
			status.Store(int64(code))
			for range 2 {
				serveLogin(s, "/v1/messages", loginBody, loginOnly())
			}
			if stayed := len(a.seen()) == 2 || len(b.seen()) == 2; stayed != login {
				t.Errorf("login %t, status %d: the session stayed: %t", login, code, stayed)
			}
		}
	}
}

// A caller's error leaves nothing behind in the load by which the least loaded
// backend is chosen: no failure, no timeout and no open request.
func TestAnswerHealth_CallersErrorIsNotLoad(t *testing.T) {
	s, status, a, _ := answerServer(t, true, "strategy: least_loaded")
	bal := s.Balancer()
	bal.Incr("b") // a is the least loaded
	status.Store(http.StatusBadRequest)
	serveLogin(s, "/v1/messages", loginBody, loginOnly())
	if n := bal.TotalInFlight(); n != 1 {
		t.Errorf("%d requests in flight, want the one on b", n)
	}
	bal.Incr("a")
	bal.Incr("b") // one on a, two on b: a penalty on a would outweigh that
	serveLogin(s, "/v1/messages", loginBody, loginOnly())
	if n := len(a.seen()); n != 2 {
		t.Errorf("a got %d requests of 2: the error counts as load", n)
	}
}
