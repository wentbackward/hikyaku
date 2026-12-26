package proxy

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// twoFormLanes has the same answer, 3 tokens in and 5 out, in both forms of
// each API.
var twoFormLanes = []struct{ path, typ, streamType, stream, object string }{
	{"/v1/chat/completions", "openai", "text/event-stream",
		"data: {\"model\":\"named\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n",
		`{"model":"named","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":3,"completion_tokens":5}}`},
	{"/v1/messages", "anthropic", "text/event-stream",
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"named\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":5}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		`{"model":"named","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":3,"output_tokens":5}}`},
	{"/api/chat", "ollama", "application/x-ndjson",
		"{\"model\":\"named\",\"message\":{\"content\":\"hi\"},\"done\":false}\n{\"done\":true,\"prompt_eval_count\":3,\"eval_count\":5}\n",
		`{"model":"named","message":{"content":"hi"},"done":true,"prompt_eval_count":3,"eval_count":5}`},
}

// Usage is read from what the provider sends, whatever the request asked for
// and whatever the Content-Type says: no answer is served without its tokens
// being counted, and each reaches the caller unchanged.
func TestAnswerForm_IsMeteredWhateverWasAsked(t *testing.T) {
	for _, lane := range twoFormLanes {
		var pretty strings.Builder
		var obj any
		_ = json.Unmarshal([]byte(lane.object), &obj)
		enc := json.NewEncoder(&pretty)
		enc.SetIndent("", "  ")
		_ = enc.Encode(obj)

		// Without "event:" lines, so that the first line counts, and up to the
		// line with the counts.
		dataLines := regexp.MustCompile(`(?m)^event: .*\n`).ReplaceAllString(lane.stream, "")
		cutOff, _, _ := strings.Cut(lane.stream, "\n\nevent: message_stop")
		cutOff = strings.TrimRight(strings.TrimSuffix(cutOff, "data: [DONE]\n\n"), "\n")

		for _, answer := range []struct {
			name, contentType, body string
			streamed                bool // for Ollama one object in one line is a stream of one line
		}{
			{"stream", lane.streamType, lane.stream, true},
			{"stream with parameters", strings.ToUpper(lane.streamType) + "; charset=utf-8", lane.stream, true},
			{"stream labeled as JSON", "application/json", lane.stream, true},
			{"stream without a label", "", lane.stream, true},
			{"stream after white space", "text/plain", "\r\n\n" + lane.stream, true},
			{"object", "application/json", lane.object, false},
			{"object without a label", "", lane.object, false},
			{"indented object", "application/json", pretty.String(), false},
			{"object after white space", "application/json", "\n\n \n" + pretty.String(), false},
			{"object labeled as a stream", lane.streamType, lane.object, lane.typ == "ollama"},
			{"indented object labeled as a stream", lane.streamType, pretty.String(), false},
			{"indented object labeled as a stream after white space", lane.streamType, "\r\n \n" + pretty.String(), false},
			{"stream after much white space", "application/json", strings.Repeat("\n", 9000) + lane.stream, true},
			{"stream after a byte order mark", lane.streamType, "\ufeff" + dataLines, true},
			{"stream labeled as JSON after a byte order mark", "application/json", "\n\ufeff" + dataLines, true},
			{"object after a byte order mark", "application/json", "\ufeff" + pretty.String(), false},
			{"object labeled as a stream after a byte order mark", lane.streamType, "\ufeff\n" + pretty.String(), false},
			{"stream without its last line end", lane.streamType, cutOff, true},
			{"object after much white space", "application/json", strings.Repeat("\n", 9000) + pretty.String(), false},
		} {
			for _, how := range []struct{ asked, gzip bool }{{true, false}, {false, false}, {true, true}, {false, true}} {
				t.Run(fmt.Sprintf("%s %s asked=%v gzip=%v", lane.typ, answer.name, how.asked, how.gzip), func(t *testing.T) {
					up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
						w.Header()["Content-Type"] = nil // no guess by net/http
						if answer.contentType != "" {
							w.Header().Set("Content-Type", answer.contentType)
						}
						if how.gzip {
							w.Header().Set("Content-Encoding", "gzip")
							zip := gzip.NewWriter(w)
							_, _ = io.WriteString(zip, answer.body)
							_ = zip.Close()
							return
						}
						// In small pieces: the form shows only after some reads.
						for _, b := range []byte(answer.body[:min(8, len(answer.body))]) {
							_, _ = w.Write([]byte{b})
							w.(http.Flusher).Flush()
						}
						_, _ = io.WriteString(w, answer.body[min(8, len(answer.body)):])
					})
					s, events, metrics := newDecideServer(t, up.URL, lane.typ, "", `
  - {virtual_model: m, backend: be}`)
					rec := serveLogin(s, lane.path, fmt.Sprintf(`{"model":"m","messages":[],"stream":%v}`, how.asked), nil)
					if rec.Code != http.StatusOK || rec.Body.String() != answer.body {
						t.Fatalf("the caller got %d %q", rec.Code, rec.Body)
					}
					if len(*events) != 1 {
						t.Fatalf("%d usage events", len(*events))
					}
					ev := (*events)[0]
					if ev.PromptTokens != 3 || ev.CompletionTokens != 5 || ev.AnsweredModel != "named" || ev.EndReason != EndComplete {
						t.Errorf("usage: %+v", ev)
					}
					// One JSON object per line is both: Ollama's lines are told
					// from one object only by the label or by what was asked.
					ambiguous := lane.typ == "ollama" && answer.contentType != lane.streamType
					if ev.Streamed != answer.streamed && !ambiguous {
						t.Errorf("Streamed = %v", ev.Streamed)
					}
					if n := metrics.counter(t, "llm_completion_tokens_total", map[string]string{"backend": "be"}); n != 5 {
						t.Errorf("%d completion tokens in the metrics", n)
					}
				})
			}
		}
	}
}

// A stream nobody asked for is passed on as it comes, and stream loop
// detection watches it.
func TestAnswerForm_UnaskedStreamIsNotHeldBack(t *testing.T) {
	release := make(chan struct{})
	up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[]}\n\n")
		w.(http.Flusher).Flush()
		<-release
	})
	s, _, _ := newDecideServer(t, up.URL, "openai", "", `
  - {virtual_model: m, backend: be}`)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	front := httptest.NewServer(mux)
	defer front.Close()
	defer close(release)

	first := make(chan string, 1)
	go func() {
		resp, err := http.Post(front.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"m","messages":[]}`))
		if err != nil {
			first <- err.Error()
			return
		}
		defer func() { _ = resp.Body.Close() }()
		buf := make([]byte, 5)
		_, _ = io.ReadFull(resp.Body, buf)
		first <- string(buf)
	}()
	select {
	case got := <-first:
		if got != "data:" {
			t.Errorf("the caller got %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Error("the first event did not reach the caller while the stream was open")
	}
}

func TestAnswerForm_UnaskedStreamIsWatchedForLoops(t *testing.T) {
	up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range 400 {
			_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"`+strings.Repeat("again ", 20)+"\"}}]}\n\n")
		}
	})
	s, events, _ := newDecideServer(t, up.URL, "openai", "", `
  - {virtual_model: m, backend: be, defenders: {stream_loop_detection: {enabled: true, channels: {content: {mode: abort}}}}}`)
	serveLogin(s, "/v1/chat/completions", `{"model":"m","messages":[],"stream":false}`, nil)
	if len(*events) != 1 || (*events)[0].EndReason != EndStreamLoopAbort {
		t.Errorf("usage: %+v", *events)
	}
}

// The headers of an answer to a request for a stream do not wait for its first
// byte, whatever its label: a model can take minutes to send it.
func TestAnswerForm_HeadersOfAnAskedStreamAreNotHeldBack(t *testing.T) {
	for _, lane := range twoFormLanes {
		for _, label := range []string{lane.streamType, "application/json"} {
			t.Run(lane.typ+" "+label, func(t *testing.T) {
				release := make(chan struct{})
				up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", label)
					w.(http.Flusher).Flush()
					<-release
				})
				s, _, _ := newDecideServer(t, up.URL, lane.typ, "", `
  - {virtual_model: m, backend: be}`)
				mux := http.NewServeMux()
				s.RegisterRoutes(mux)
				front := httptest.NewServer(mux)
				defer front.Close()
				defer close(release)

				client := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 10 * time.Second}}
				resp, err := client.Post(front.URL+lane.path, "application/json", strings.NewReader(`{"model":"m","messages":[],"stream":true}`))
				if err != nil {
					t.Fatalf("no headers while the backend had sent no body: %v", err)
				}
				_ = resp.Body.Close()
			})
		}
	}
}

// An answer that breaks off is an upstream error. When a stream was asked for,
// the 200 is out already, and there is one usage event, whatever came.
func TestAnswerForm_BrokenOff(t *testing.T) {
	for _, lane := range twoFormLanes {
		for _, start := range []string{"\n", "{", "{\n", "{\n  \"model\": \"named\","} {
			t.Run(fmt.Sprintf("%s %q", lane.typ, start), func(t *testing.T) {
				up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Content-Length", "100")
					_, _ = io.WriteString(w, start)
				})
				s, events, _ := newDecideServer(t, up.URL, lane.typ, "", `
  - {virtual_model: m, backend: be}`)
				rec := serveLogin(s, lane.path, `{"model":"m","messages":[],"stream":false}`, nil)
				if rec.Code != http.StatusBadGateway {
					t.Errorf("status %d: %s", rec.Code, rec.Body)
				}
				*events = nil
				func() {
					defer func() { _ = recover() }() // the connection is aborted
					serveLogin(s, lane.path, `{"model":"m","messages":[],"stream":true}`, nil)
				}()
				if n := len(*events); n != 1 || (*events)[0].EndReason != EndUpstreamError || (*events)[0].Status != http.StatusOK {
					t.Errorf("usage: %+v", *events)
				}
			})
		}
	}
}

// The cap on one line of a stream is none on an object that comes instead.
func TestAnswerForm_ObjectIsUnderTheBodyCap(t *testing.T) {
	for _, lane := range twoFormLanes[:2] {
		body := `{"pad":"` + strings.Repeat("x", 2<<20) + `",` + lane.object[1:]
		up := newLoginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", lane.streamType)
			_, _ = io.WriteString(w, body)
		})
		s, events, _ := newDecideServer(t, up.URL, lane.typ, ", max_response_line_mb: 1", `
  - {virtual_model: m, backend: be}`)
		rec := serveLogin(s, lane.path, `{"model":"m","messages":[],"stream":true}`, nil)
		if rec.Body.String() != body || len(*events) != 1 || (*events)[0].CompletionTokens != 5 {
			t.Errorf("%s: %d bytes of %d, usage %+v", lane.typ, rec.Body.Len(), len(body), *events)
		}
	}
}

// The provider gets one "stream", a boolean, and no other spelling of the
// members that decide whether usage is reported.
func TestStreamValue_IsNormalised(t *testing.T) {
	for _, lane := range twoFormLanes {
		up := newLoginUpstream(t, nil)
		s, _, _ := newDecideServer(t, up.URL, lane.typ, "", `
  - {virtual_model: m, backend: be}
  - {virtual_model: default-on, backend: be, defaults: {stream: true}}`)
		for _, value := range []string{`"true"`, `1`, `0`, `"secret words"`, `[]`, `{}`} {
			body := `{"model":"m","messages":[],"stream":` + value + `}`
			rec := serveLogin(s, lane.path, body, nil)
			if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "secret") || !strings.Contains(rec.Body.String(), "stream") {
				t.Errorf("%s stream %s: status %d: %s", lane.typ, value, rec.Code, rec.Body)
			}
			if _, err := s.Generation().Decide(httptest.NewRequest(http.MethodPost, lane.path, http.NoBody), []byte(body)); !errors.Is(err, ErrInvalidBody) {
				t.Errorf("%s stream %s: Decide says %v", lane.typ, value, err)
			}
		}
		if n := len(up.all()); n != 0 {
			t.Errorf("%s: %d refused requests reached the backend", lane.typ, n)
		}

		serveLogin(s, lane.path, `{"model":"default-on","messages":[],"stream":null,"Stream":false,"\u017ftream":false,`+
			`"STREAM_OPTIONS":{"include_usage":false},"stream_options":{"Include_Usage":false,"other":1},"options":{"Stream":false}}`, nil)
		var got map[string]any
		_ = json.Unmarshal(up.bodies[len(up.bodies)-1], &got)
		delete(got, "model")
		delete(got, "messages")
		want := `{"stream":true,"stream_options":{"other":1}}`
		switch lane.typ {
		case "openai":
			want = `{"options":{"Stream":false},"stream":true,"stream_options":{"include_usage":true,"other":1}}`
		case "anthropic":
			want = `{"options":{"Stream":false},"stream":true,"stream_options":{"other":1}}`
		}
		if sent, _ := json.Marshal(got); string(sent) != want {
			t.Errorf("%s: the backend got %s", lane.typ, sent)
		}
	}
	// An endpoint that never streams ignores the member, as before.
	up := newLoginUpstream(t, nil)
	s, _, _ := newDecideServer(t, up.URL, "openai", "", `
  - {virtual_model: m, backend: be}`)
	if rec := serveLogin(s, "/v1/embeddings", `{"model":"m","input":"x","stream":"no"}`, nil); rec.Code != http.StatusOK {
		t.Errorf("embeddings: status %d", rec.Code)
	}
}
