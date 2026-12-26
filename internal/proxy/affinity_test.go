package proxy

import (
	"net/http"
	"strings"
	"testing"
)

// How many sessions a group tells apart in the requests it gets.
func TestAffinity_WhatMakesASession(t *testing.T) {
	type request struct{ session, agent, opening string }
	project := strings.Repeat("the same project text ", 200) // 4400 bytes
	for name, tc := range map[string]struct {
		affinity string
		requests []request
		want     int
	}{
		"same project text, other sessions": {"", []request{{"s1", "", project}, {"s2", "", project}, {"s1", "", project}}, 2},
		"a session whose opening changes":   {"", []request{{"s1", "", "one"}, {"s1", "", "a summary"}}, 1},
		"the agents of a session":           {"", []request{{"s1", "", "x"}, {"s1", "a1", "x"}, {"s1", "a2", "x"}, {"s1", "a1", "x"}}, 3},
		"no session id":                     {"", []request{{"", "", project + "one"}, {" ", "", project + "two"}, {"", "a1", project + "one"}}, 2},
		"the setting's own name":            {"affinity: {key: session}", []request{{"s1", "", "x"}, {"s2", "", "x"}}, 2},
		"first_user_message":                {"affinity: {key: first_user_message}", []request{{"s1", "", "x"}, {"s2", "", "x"}}, 1},
		"a limit that is set":               {"affinity: {max_content_bytes: 2048}", []request{{"", "", project + "one"}, {"", "", project + "two"}}, 1},
		"another header":                    {"affinity: {key: 'header:X-Claude-Code-Agent-Id'}", []request{{"s1", "a1", "x"}, {"s2", "a1", "y"}}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			up := newLoginUpstream(t, nil)
			s := newLoginServer(t, `
server: {allow_plaintext: true}
backends:
  - {id: a, type: anthropic, base_url: "`+up.URL+`", group: g}
  - {id: b, type: anthropic, base_url: "`+up.URL+`", group: g}
groups:
  g: {`+tc.affinity+`}
routes: [{virtual_model: m, backend_group: g}]
`)
			logged := captureLog(t)
			for _, r := range tc.requests {
				h := http.Header{}
				if r.session != "" {
					h.Set("X-Claude-Code-Session-Id", r.session)
				}
				if r.agent != "" {
					h.Set("X-Claude-Code-Agent-Id", r.agent)
				}
				if rec := serveLogin(s, "/v1/messages", `{"model":"m","messages":[{"role":"user","content":"`+r.opening+`"}]}`, h); rec.Code != http.StatusOK {
					t.Fatalf("status %d: %s", rec.Code, rec.Body)
				}
			}
			if n := s.Balancer().AffinityCacheSize(); n != tc.want {
				t.Errorf("%d sessions, want %d", n, tc.want)
			}
			if strings.Contains(logged.String(), "=s1") {
				t.Errorf("the log holds a session id: %s", logged)
			}
		})
	}
}
