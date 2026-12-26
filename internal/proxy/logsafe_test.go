package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/logger"
)

// Strings become their length; numbers, booleans and nil stay; lists are walked;
// objects, whose names can be a caller's text, are counted; the input is not
// modified.
func TestLogParams_RedactsStringsKeepsNumbers(t *testing.T) {
	in := map[string]interface{}{
		"temperature": 0.7,
		"seed":        42,
		"stream":      true,
		"none":        nil,
		"stop":        []interface{}{"secret one", "two"},
		"nested":      map[string]interface{}{"effort": "high", "budget": 1024.0},
		"typed":       []string{"x"},
	}
	got := fmt.Sprintf("%v", logParams(in))
	want := "map[nested:<object len=2> none:<nil> seed:42 stop:[<string len=10> <string len=3>] stream:true temperature:0.7 typed:<[]string>]"
	if got != want {
		t.Errorf("logParams:\n got %s\nwant %s", got, want)
	}
	if in["stop"].([]interface{})[0] != "secret one" {
		t.Error("logParams modified its input")
	}
}

func TestLogParams_Empty(t *testing.T) {
	if got := logParams(nil); len(got) != 0 {
		t.Errorf("logParams(nil) = %v, want empty", got)
	}
}

// Known roles are logged; any other value, being caller text, is not.
func TestLogRole(t *testing.T) {
	cases := map[interface{}]string{
		"user": "user", "assistant": "assistant", "system": "system", "developer": "developer",
		"tool": "tool", "function": "function", nil: "<none>", "secret prompt": "<non-standard>",
		"": "<non-standard>", 7: "<non-standard>",
	}
	for in, want := range cases {
		if got := logRole(in); got != want {
			t.Errorf("logRole(%v) = %q, want %q", in, got, want)
		}
	}
}

// At level 1 an upstream error is logged as its status, request id and body
// length, never its text.
func TestLog_UpstreamErrorStatusAndLengthAtRequestLevel(t *testing.T) {
	t.Cleanup(logger.Reload)
	t.Setenv("LOG_LEVEL", "1")
	logger.Reload()
	buf := captureLog(t)

	const errBody = `{"error":"bad input: the private prompt"}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(errBody))
	}))
	defer up.Close()
	s := newCredServer(t, up.URL, "openai", "", "", "")
	got := sendMarkerRequest(t, s, "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	if got != errBody {
		t.Fatalf("client body = %q, want the upstream error forwarded", got)
	}

	out := buf.String()
	want := fmt.Sprintf("upstream error status=422 body_bytes=%d", len(errBody))
	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, want) {
			line = l
		}
	}
	if line == "" || !strings.Contains(line, "[req] [") {
		t.Errorf("want a [req] line with the request id and %q, got:\n%s", want, out)
	}
	if strings.Contains(out, "private prompt") {
		t.Errorf("level 1 logged the upstream error text:\n%s", out)
	}
}

// A header value is printed as far as core or the configuration knows it; of
// the rest, names included, the log has the number or the length.
func TestLogHeaders_PrintsOnlyWhatIsKnown(t *testing.T) {
	cfg, err := config.Parse([]byte(`
server: {allow_plaintext: true}
backends: [{id: be, type: openai, base_url: "http://127.0.0.1:1", group: g, headers: {remove: [X-From-Backend]}}]
groups: {g: {affinity: {key: "header:X-From-Group"}}}
routes: [{virtual_model: m, backend_group: g, headers: {add: {anthropic-beta: "own-beta-1, own-beta-2"}, rename: {X-Old: X-New}}}]
`))
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{
		"Content-Type":     {"Application/JSON; charset=utf-8"},
		"Content-Length":   {"42"},
		"Accept":           {"application/json, text/event-stream;q=0.9, secret/type, */*;secret=1"},
		"Accept-Encoding":  {"gzip, secret"},
		"anthropic-beta":   {"context-1m-2025-08-07,secret-beta", "own-beta-2, context-1m-2025-08-07, secret-beta-2"},
		"Openai-Beta":      {"secret=v2"},
		"X-Title":          {"my secret project"},
		"Authorization":    {"Bearer sk-x"},
		"X-From-Backend":   {"abc"},
		"X-From-Group":     {"abcd"},
		"X-Old":            {"abcde"},
		"X-Secret-Project": {"x"},
		"Secret":           {"x", "y"},
	}
	want := map[string]string{
		"Content-Type":    "application/json;charset=utf-8",
		"Content-Length":  "42",
		"Accept":          "application/json, text/event-stream;q=0.9, <others=2>",
		"Accept-Encoding": "gzip, <others=1>",
		"Anthropic-Beta":  "context-1m-2025-08-07, own-beta-2, <others=2>",
		"Openai-Beta":     "<others=1>",
		"X-Title":         "<len=17>",
		"Authorization":   "<len=11>",
		"X-From-Backend":  "<len=3>",
		"X-From-Group":    "<len=4>",
		"X-Old":           "<len=5>",
	}
	got, others := logHeaders(cfg, h)
	if !reflect.DeepEqual(got, want) || others != 2 {
		t.Errorf("got %v and %d others, want %v and 2", got, others, want)
	}
}

// The User-Agent is printed when it is a known client with a plain version.
func TestLogUserAgent(t *testing.T) {
	for in, want := range map[string]string{
		"Go-http-client/1.1":                 "Go-http-client/1.1",
		"curl/8.5.0":                         "curl/8.5.0",
		"Anthropic/Python 0.40.0":            "Anthropic/Python <len=7>",
		"OpenAI/JS 4.0 (secret comment)":     "OpenAI/JS <len=21>",
		"claude-cli/2.1.358 (external, cli)": "claude-cli/2.1.358 <len=16>",
		"":                                   "<len=0>",
		" leading-space":                     "<len=14>",
		"secret-project/1.0":                 "<len=18>",
		"secret":                             "<len=6>",
		"curl/secret":                        "<len=11>",
		"curl/1.0;secret":                    "<len=15>",
		"curl/" + strings.Repeat("1", 40):    "<len=45>",
	} {
		if got := logUserAgent(in); got != want {
			t.Errorf("logUserAgent(%q) = %q, want %q", in, got, want)
		}
	}
}

// A model name is printed only when it names a configured route or alias;
// anything else, and a passthrough real model, is its length.
func TestLogModels(t *testing.T) {
	cfg, err := config.Parse([]byte(`
server:
  allow_plaintext: true
backends:
  - id: be
    type: openai
    base_url: "http://127.0.0.1:1"
routes:
  - virtual_model: fast
    alias: [quick]
    backend: be
    real_model: vendor/fast-1
`))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ virtual, real, wantV, wantR string }{
		{"fast", "vendor/fast-1", "fast", "vendor/fast-1"},
		{"quick", "vendor/fast-1", "quick", "vendor/fast-1"},
		{"secret prompt", "secret prompt", "<unknown model len=13>", "<unknown model len=13>"},
		{"Fast", "Fast", "<unknown model len=4>", "<unknown model len=4>"},
		{"", "", "<unknown model len=0>", "<unknown model len=0>"},
		{"secret", "other", "<unknown model len=6>", "<unknown model len=5>"},
	}
	for _, c := range cases {
		v, r := logModels(cfg, c.virtual, c.real)
		if v != c.wantV || r != c.wantR {
			t.Errorf("logModels(%q, %q) = %q, %q; want %q, %q", c.virtual, c.real, v, r, c.wantV, c.wantR)
		}
	}
	if v, _ := logModels(nil, "fast", "fast"); v != "<unknown model len=4>" {
		t.Errorf("logModels(nil cfg) = %q, want the length", v)
	}
}

// The upstream response id on the trip line is printed only when it is a
// short token; anything longer or with other characters is its length.
func TestLogUpstreamID(t *testing.T) {
	cases := map[string]string{
		"":                      `""`,
		"chatcmpl-abc123":       "chatcmpl-abc123",
		"msg_01XyZ:a/b@c.d":     "msg_01XyZ:a/b@c.d",
		strings.Repeat("a", 64): strings.Repeat("a", 64),
		strings.Repeat("a", 65): "<len=65>",
		"id with spaces":        "<len=14>",
		"id\nnewline":           "<len=10>",
		"idé":                   "<len=4>",
	}
	for in, want := range cases {
		if got := logUpstreamID(in); got != want {
			t.Errorf("logUpstreamID(%q) = %q, want %q", in, got, want)
		}
	}
}

// Backend base URLs are logged without user info or query string.
func TestLog_TargetURLWithoutUserInfo(t *testing.T) {
	t.Cleanup(logger.Reload)
	t.Setenv("LOG_LEVEL", "2")
	logger.Reload()
	buf := captureLog(t)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer up.Close()
	withCreds := strings.Replace(up.URL, "http://", "http://user:basicsecret@", 1) + "/v1?key=querysecret"
	s := newCredServer(t, withCreds, "openai", "", "", "")
	sendMarkerRequest(t, s, "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	out := buf.String()
	if strings.Contains(out, "basicsecret") || strings.Contains(out, "querysecret") {
		t.Errorf("log carries base_url user info or query:\n%s", out)
	}
	if !strings.Contains(out, "target="+up.URL+"/v1 ") {
		t.Errorf("log missing the stripped target %s/v1:\n%s", up.URL, out)
	}
}
