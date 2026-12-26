package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/journal"
	"github.com/wentbackward/hikyaku/internal/logger"
	"github.com/wentbackward/hikyaku/internal/telemetry"
)

// loginToken is the secret part of the caller's own provider login. It may
// reach the selected backend and nothing else.
const (
	loginToken  = "caller-login.8c1f+e2/77_~x=="
	loginHeader = "Bearer " + loginToken
	loginBody   = `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`
	forwardYAML = "\n    forward_caller_authorization: true"
)

// loginUpstream is a fake backend that records every request it gets and
// answers with reply ({} when nil).
type loginUpstream struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*http.Request
	bodies   [][]byte
}

func newLoginUpstream(t *testing.T, reply http.HandlerFunc) *loginUpstream {
	t.Helper()
	u := &loginUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.requests = append(u.requests, &http.Request{Method: r.Method, URL: r.URL, Header: r.Header.Clone()})
		u.bodies = append(u.bodies, body)
		u.mu.Unlock()
		if reply != nil {
			reply(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(u.Close)
	return u
}

// seen returns the callers' requests, leaving out what the proxy asks a group's
// members by itself; all returns both.
func (u *loginUpstream) seen() []*http.Request {
	var out []*http.Request
	for _, r := range u.all() {
		if r.URL.Path == "/v1/messages" {
			out = append(out, r)
		}
	}
	return out
}

func (u *loginUpstream) all() []*http.Request {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]*http.Request(nil), u.requests...)
}

func parseLoginConfig(t *testing.T, yaml string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return cfg
}

func newLoginServer(t *testing.T, yaml string, opts ...Option) *Server {
	t.Helper()
	metrics, _, _ := telemetry.Init()
	s := New("test", "inspect", parseLoginConfig(t, yaml), metrics, nil, opts...)
	t.Cleanup(func() { stopBalancer(s) })
	return s
}

// stopBalancer ends s's background checks: they would go on to a closed
// upstream's port, which another test may have been given since.
func stopBalancer(s *Server) {
	if bal := s.state.Load().bal; bal != nil {
		bal.Stop()
	}
}

// serveLogin sends body through the full mux with exactly the given headers.
func serveLogin(s *Server, target, body string, h http.Header) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	for k, vs := range h {
		req.Header[k] = vs
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func loginOnly() http.Header { return http.Header{"Authorization": {loginHeader}} }

// Only Authorization is sent on; the caller's other credentials are not. The
// provider's protocol (its headers, the query, unknown body fields) arrives
// as the client sent it.
func TestCallerAuth_ForwardsTheLoginAndTheProtocolUnchanged(t *testing.T) {
	up := newLoginUpstream(t, nil)
	s := newCredServer(t, up.URL, "anthropic", "", forwardYAML, "")
	h := http.Header{}
	for k, v := range callerCredentials {
		h.Set(k, v)
	}
	h.Set("Authorization", loginHeader)
	protocol := http.Header{
		"Anthropic-Beta":         {"oauth-2025-04-20,feature-a", "feature-b"},
		"Anthropic-Version":      {"2023-06-01"},
		"Anthropic-Unknown-Next": {"some value"},
	}
	for k, vs := range protocol {
		h[k] = vs
	}
	body := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"unknown_field":{"a":[1,"<b>",null]},"context_management":{"edits":[]}}`
	if rec := serveLogin(s, "/v1/messages?beta=true", body, h); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	got := up.seen()[0]
	assertOnlyCredential(t, got.Header, map[string]string{"Authorization": loginHeader})
	for k, vs := range protocol {
		if !reflect.DeepEqual(got.Header[k], vs) {
			t.Errorf("%s = %q, want %q", k, got.Header[k], vs)
		}
	}
	if got.URL.RawQuery != "beta=true" {
		t.Errorf("query = %q, want beta=true", got.URL.RawQuery)
	}
	var sent, received map[string]any
	_ = json.Unmarshal([]byte(body), &sent)
	_ = json.Unmarshal(up.bodies[0], &received)
	sent["model"] = "real-m"
	if !reflect.DeepEqual(sent, received) {
		t.Errorf("body = %v, want %v", received, sent)
	}
}

// A request that does not carry exactly one usable login is refused in the
// provider's own error form before any upstream call, and holds nothing. One
// that names Authorization in Connection counts as carrying none.
func TestCallerAuth_RefusesARequestWithoutExactlyOneLogin(t *testing.T) {
	cases := map[string]http.Header{
		"missing":                    {},
		"only an api key":            {"X-Api-Key": {"k"}},
		"empty":                      {"Authorization": {""}},
		"no token":                   {"Authorization": {"Bearer"}},
		"blank token":                {"Authorization": {"Bearer   "}},
		"another scheme":             {"Authorization": {"Basic dTpw"}},
		"no scheme":                  {"Authorization": {loginToken}},
		"two headers":                {"Authorization": {loginHeader, loginHeader}},
		"one empty, one login":       {"Authorization": {"", loginHeader}},
		"two names":                  {"Authorization": {loginHeader}, "authorization": {loginHeader}},
		"two in one value":           {"Authorization": {loginHeader + ", " + loginHeader}},
		"control character":          {"Authorization": {loginHeader + "\r\nX-Evil: 1"}},
		"named in Connection":        {"Authorization": {loginHeader}, "Connection": {"Authorization"}},
		"named in a Connection list": {"Authorization": {loginHeader}, "connection": {"close", "x, AUTHORIZATION"}},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			up := newLoginUpstream(t, nil)
			s := newLoginServer(t, loginGroupYAML(up.URL, up.URL, true, true))
			rec := serveLogin(s, "/v1/messages", loginBody, h)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401: %s", rec.Code, rec.Body.String())
			}
			var e struct {
				Type  string `json:"type"`
				Error struct{ Type, Message string }
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Type != "error" ||
				e.Error.Type != "authentication_error" || e.Error.Message == "" {
				t.Errorf("not an Anthropic authentication error: %s", rec.Body.String())
			}
			if rec.Header().Get("WWW-Authenticate") == "" || rec.Header().Get("Content-Type") != "application/json" {
				t.Errorf("headers = %v", rec.Header())
			}
			if strings.Contains(rec.Body.String(), loginToken) {
				t.Error("the refusal quotes the login")
			}
			if n := len(up.seen()); n != 0 {
				t.Errorf("%d upstream calls, want none", n)
			}
			if n := s.state.Load().bal.TotalInFlight(); n != 0 {
				t.Errorf("%d requests still counted in flight", n)
			}
		})
	}
}

// loginGroupYAML is route m over group g with two anthropic backends, which
// forward the login or not.
func loginGroupYAML(urlA, urlB string, forwardA, forwardB bool) string {
	return fmt.Sprintf(`
server: {allow_plaintext: true, passthrough_unrouted: true}
backends:
  - {id: a, type: anthropic, base_url: %q, group: g, forward_caller_authorization: %t}
  - {id: b, type: anthropic, base_url: %q, group: g, forward_caller_authorization: %t, default: true}
groups:
  g: {strategy: round_robin, affinity: {key: none}}
routes:
  - {virtual_model: m, backend_group: g}
`, urlA, forwardA, urlB, forwardB)
}

// In a group, the backend selected for the request decides, not the group.
func TestCallerAuth_GroupSendsTheLoginOnlyToTheBackendThatForwards(t *testing.T) {
	for _, forwardA := range []bool{true, false} {
		a, b := newLoginUpstream(t, nil), newLoginUpstream(t, nil)
		s := newLoginServer(t, loginGroupYAML(a.URL, b.URL, forwardA, !forwardA))
		for range 6 {
			if rec := serveLogin(s, "/v1/messages", loginBody, loginOnly()); rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
		}
		with, without := a, b
		if !forwardA {
			with, without = b, a
		}
		assertLogins(t, with, true)
		assertLogins(t, without, false)
	}
}

// assertLogins checks that u served requests, all with the login or all
// without any credential.
func assertLogins(t *testing.T, u *loginUpstream, want bool) {
	t.Helper()
	reqs := u.seen()
	if len(reqs) == 0 {
		t.Error("a backend got no request; the test proves nothing")
	}
	for _, r := range reqs {
		if want {
			assertOnlyCredential(t, r.Header, map[string]string{"Authorization": loginHeader})
		} else {
			assertOnlyCredential(t, r.Header, nil)
		}
	}
}

// An unrouted model goes to the default backend, whose own setting decides.
func TestCallerAuth_UnroutedModelFollowsTheDefaultBackend(t *testing.T) {
	for _, forwards := range []bool{true, false} {
		a, b := newLoginUpstream(t, nil), newLoginUpstream(t, nil)
		s := newLoginServer(t, loginGroupYAML(a.URL, b.URL, !forwards, forwards))
		body := strings.Replace(loginBody, `"m"`, `"not-routed"`, 1)
		if rec := serveLogin(s, "/v1/messages", body, loginOnly()); rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		assertLogins(t, b, forwards)
	}
}

// A redirect is the client's to follow: the proxy never takes the login to
// the address a backend names.
func TestCallerAuth_RedirectIsNotFollowed(t *testing.T) {
	other := newLoginUpstream(t, nil)
	up := newLoginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/messages", http.StatusTemporaryRedirect)
	})
	s := newCredServer(t, up.URL, "anthropic", "", forwardYAML, "")
	if rec := serveLogin(s, "/v1/messages", loginBody, loginOnly()); rec.Code != http.StatusTemporaryRedirect {
		t.Errorf("status %d, want the 307 passed on", rec.Code)
	}
	if n := len(other.seen()); n != 0 {
		t.Errorf("the redirect target got %d requests", n)
	}
}

func loginSingleYAML(server, url string, forward bool) string {
	return fmt.Sprintf(`
server: {allow_plaintext: true%s}
backends:
  - {id: be, type: anthropic, base_url: %q, forward_caller_authorization: %t}
routes:
  - {virtual_model: m, backend: be}
`, server, url, forward)
}

// A reload that moves a backend id to another address while a request runs
// takes the login with neither: the running request keeps its own
// configuration's address, the next one follows the new setting.
func TestCallerAuth_ReloadDuringARequestKeepsAddressAndSettingTogether(t *testing.T) {
	first, second := newLoginUpstream(t, nil), newLoginUpstream(t, nil)
	next := parseLoginConfig(t, loginSingleYAML("", second.URL, false))
	var s *Server
	var once sync.Once
	s = newLoginServer(t, loginSingleYAML("", first.URL, true),
		WithGenerationAdmission(func(context.Context, Generation) error {
			once.Do(func() { s.Reload(next) }) //nolint:contextcheck // a reload outlives the request admitted meanwhile
			return nil
		}))
	for range 2 {
		if rec := serveLogin(s, "/v1/messages", loginBody, loginOnly()); rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
	assertLogins(t, first, true)
	assertLogins(t, second, false)
}

// hookBody runs hook when the request body is first read.
type hookBody struct {
	io.Reader
	hook func()
}

func (b *hookBody) Read(p []byte) (int, error) {
	if b.hook != nil {
		b.hook()
		b.hook = nil
	}
	return b.Reader.Read(p)
}

// A request authenticated with server.api_key carries the proxy's key, not a
// login. When a reload drops that key and turns forwarding on before the body
// has arrived, the key must not go to the provider.
func TestCallerAuth_ReloadNeverForwardsTheProxysOwnKey(t *testing.T) {
	up := newLoginUpstream(t, nil)
	s := newLoginServer(t, loginSingleYAML(", api_key: shared-key", up.URL, false))
	next := parseLoginConfig(t, loginSingleYAML("", up.URL, true))
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages",
		&hookBody{Reader: strings.NewReader(loginBody), hook: func() { s.Reload(next) }})
	req.Header.Set("Authorization", "Bearer shared-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status %d, want 401: %s", rec.Code, rec.Body.String())
	}
	if n := len(up.seen()); n != 0 {
		t.Errorf("the provider got %d requests, Authorization %q", n, up.seen()[0].Header["Authorization"])
	}
}

// The provider's rate limit answer reaches the caller as sent: its headers,
// status and error body.
func TestCallerAuth_ProviderErrorReachesTheCallerUnchanged(t *testing.T) {
	const errBody = `{"type":"error","error":{"type":"rate_limit_error","message":"slow <down>"},"request_id":"req_1"}` + "\n"
	want := map[string]string{
		"Anthropic-Ratelimit-Unified-Status": "rejected",
		"Anthropic-Ratelimit-Unified-Reset":  "1790000000",
		"Retry-After":                        "17",
		"X-Should-Retry":                     "false",
	}
	up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range want {
			w.Header().Set(k, v)
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(errBody))
	})
	s := newCredServer(t, up.URL, "anthropic", "", forwardYAML, "")
	rec := serveLogin(s, "/v1/messages", loginBody, loginOnly())
	if rec.Code != http.StatusTooManyRequests || rec.Body.String() != errBody {
		t.Errorf("got %d %q", rec.Code, rec.Body.String())
	}
	for k, v := range want {
		if rec.Header().Get(k) != v {
			t.Errorf("%s = %q, want %q", k, rec.Header().Get(k), v)
		}
	}
}

// A ping reaches the client while the provider holds the stream open, and
// the finished stream is metered in every token class.
func TestCallerAuth_StreamPassesPingsAtOnceAndIsMetered(t *testing.T) {
	const ping = "event: ping\ndata: {\"type\": \"ping\"}\n\n"
	release := make(chan struct{})
	fixture := readUsageFixture(t, "anthropic_messages_stream_cache_tiers.sse")
	up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ping)
		_ = http.NewResponseController(w).Flush()
		<-release
		_, _ = io.WriteString(w, fixture)
	})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	events := make(chan UsageEvent, 1)
	s := newLoginServer(t, loginSingleYAML("", up.URL, true), WithUsageObserver(func(ev UsageEvent) { events <- ev }))
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	front := httptest.NewServer(mux)
	defer front.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+"/v1/messages",
		strings.NewReader(strings.Replace(loginBody, "{", `{"stream":true,`, 1)))
	req.Header = loginOnly()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got := make([]byte, len(ping))
	if _, err := io.ReadFull(resp.Body, got); err != nil || string(got) != ping {
		t.Fatalf("before the stream went on: %q, %v; want the ping", got, err)
	}
	close(release)
	released = true
	rest, err := io.ReadAll(resp.Body)
	if err != nil || string(rest) != fixture {
		t.Errorf("the rest of the stream was changed (%v): %q", err, rest)
	}
	want := usageCounts{prompt: 2048, completion: 503, cacheRead: 1800, cacheWrite: 248, cacheWrite5m: 148, cacheWrite1h: 100}
	if ev := <-events; eventCounts(ev) != want {
		t.Errorf("usage = %+v, want %+v", eventCounts(ev), want)
	}
}

// What the proxy asks a group's members by itself, its alive checks included,
// carries no login, also after one was served.
func TestCallerAuth_AliveChecksCarryNoLogin(t *testing.T) {
	up := newLoginUpstream(t, nil)
	yaml := strings.Replace(loginGroupYAML(up.URL, up.URL, true, true), "affinity:",
		"monitoring: {alive: {enabled: \"true\", interval_seconds: 3600, probes: [{type: http_get, path: alive-get}]}}, affinity:", 1)
	aliveChecks := func() (n int) {
		for _, r := range up.all() {
			if r.URL.Path != "/v1/messages" {
				assertOnlyCredential(t, r.Header, nil)
			}
			if strings.Contains(r.URL.Path, "alive-get") {
				n++
			}
		}
		return n
	}
	waitFor := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); aliveChecks() < n; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d alive checks arrived, want %d", aliveChecks(), n)
			}
		}
	}
	s := newLoginServer(t, yaml)
	waitFor(2) // one per backend
	if rec := serveLogin(s, "/v1/messages", loginBody, loginOnly()); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	s.Reload(parseLoginConfig(t, yaml)) // a new balancer checks at once
	waitFor(4)
}

// echoTransport fails every request with an error that quotes its login.
type echoTransport struct{}

func (echoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("handshake refused for " + r.Header.Get("Authorization"))
}

// loginLeakRun sends logins that succeed, are refused by the proxy, and are
// quoted back by the provider (in an error, a completion and a stream) or by
// the transport's error, at the given log level. It returns the log, the
// journal, the metrics and the text of the proxy's own errors.
func loginLeakRun(t *testing.T, level string, setup func(*Server)) map[string]string {
	t.Helper()
	t.Cleanup(logger.Reload)
	t.Setenv("LOG_LEVEL", level)
	logger.Reload()
	buf := captureLog(t)
	m, lr := newLoopMetrics(t)

	var mu sync.Mutex
	var journaled bytes.Buffer
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = io.Copy(&journaled, r.Body)
	}))
	defer collector.Close()
	jrn, err := journal.New(strings.TrimPrefix(collector.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}

	// The login ends on both sides of the 1024 bytes of an error body that
	// are logged, so a cut must not leave part of it behind.
	pad := strings.Repeat("x", maxErrorBodyLog-len(`{"error":"`)-len(loginToken)/2-len("Bearer "))
	replies := []http.HandlerFunc{
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"error":"%s%s"}`, pad, r.Header.Get("Authorization"))
		},
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"content":[{"type":"text","text":"got %s"}],"usage":{"input_tokens":1,"output_tokens":1}}`, r.Header.Get("Authorization"))
		},
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"got %s\"}}\n\n", r.Header.Get("Authorization"))
		},
	}
	send := func(url, body string, h http.Header, opts ...Option) string {
		cfg := parseLoginConfig(t, loginGroupYAML(url, url, true, true))
		s := New("test", "inspect", cfg, m, jrn, opts...)
		t.Cleanup(func() { stopBalancer(s) })
		if setup != nil {
			setup(s)
		}
		return serveLogin(s, "/v1/messages", body, h).Body.String()
	}
	stream := strings.Replace(loginBody, "{", `{"stream":true,`, 1)
	for i, reply := range replies {
		body := loginBody
		if i == 2 {
			body = stream
		}
		if got := send(newLoginUpstream(t, reply).URL, body, loginOnly()); !strings.Contains(got, loginToken) {
			t.Errorf("reply %d: the provider's answer was changed on its way to the caller: %s", i, got)
		}
	}
	errs := send("https://provider.example", loginBody, loginOnly(), WithTransportFactory(staticFactory{rt: echoTransport{}}))
	if !strings.Contains(errs, "handshake refused") {
		t.Errorf("the transport's error did not surface: %s", errs)
	}
	errs += send("https://provider.example", loginBody, http.Header{"Authorization": {loginHeader, loginHeader}})

	var metrics bytes.Buffer
	if err := json.NewEncoder(&metrics).Encode(lr.collect(t)); err != nil {
		t.Fatal(err)
	}
	if err := jrn.Shutdown(context.Background()); err != nil { // sends what is queued
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	return map[string]string{"journal": journaled.String(), "log": buf.String(), "metrics": metrics.String(), "error text": errs}
}

// assertNoLogin fails where any recognizable part of the login is in text, in
// any letter case.
func assertNoLogin(t *testing.T, where, text string) {
	t.Helper()
	if i := strings.Index(strings.ToLower(text), "caller-l"); i >= 0 {
		t.Errorf("the login is in the %s: ...%s", where, text[max(0, i-200):min(len(text), i+60)])
	}
}

// No log level, journal entry, metric or error text shows the login, in either build, even
// when the provider or the transport quotes it.
func TestCallerAuth_LoginInNoLogJournalMetricOrErrorText(t *testing.T) {
	for _, level := range []string{"0", "1", "2", "3", "4"} {
		t.Run("level"+level, func(t *testing.T) {
			out := loginLeakRun(t, level, nil)
			for where, text := range out {
				if text == "" {
					t.Errorf("no %s; the test proves nothing", where)
				}
				assertNoLogin(t, where, text)
			}
			if level == "2" && !strings.Contains(out["log"], "auth=caller") {
				t.Errorf("level 2 should say whose credential was sent:\n%s", out["log"])
			}
		})
	}
}

// When the transport retries a request, because the provider closed the kept
// connection it was sent on, the retry carries the same login and body.
func TestCallerAuth_TransportRetryCarriesTheSameLogin(t *testing.T) {
	var calls atomic.Int64
	up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 2 { // the first request on the reused connection
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	s := newLoginServer(t, loginSingleYAML("", up.URL, true))
	h := loginOnly()
	h.Set("Idempotency-Key", "k") // lets net/http repeat a POST
	for range 2 {
		if rec := serveLogin(s, "/v1/messages", loginBody, h); rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
	if n := len(up.seen()); n != 3 {
		t.Fatalf("the provider got %d requests, want 3 (one retry)", n)
	}
	assertLogins(t, up, true)
	if !bytes.Equal(up.bodies[1], up.bodies[2]) {
		t.Errorf("the retry sent %q, the first attempt %q", up.bodies[2], up.bodies[1])
	}
}
