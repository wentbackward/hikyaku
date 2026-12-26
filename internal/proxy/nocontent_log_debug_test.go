//go:build !hardened

package proxy

// Default-build assertions over the no-content harness
// (nocontent_log_test.go). nocontent_log_hardened_test.go asserts the same
// traffic under -tags hardened.

import (
	"regexp"
	"strings"
	"testing"

	"github.com/wentbackward/hikyaku/internal/logger"
)

// Levels 1 and 2 never log request or response content: no prompt, system
// prompt, tool definition or argument, completion, stream chunk, stop
// sequence, role or upstream error text, on any lane, for 2xx, 4xx and 5xx
// responses, streamed or not, and for streams cut off mid-body or before
// their headers.
func TestLog_NoContentAtRequestAndHeaderLevels(t *testing.T) {
	for _, level := range []string{"1", "2"} {
		t.Run("level"+level, func(t *testing.T) {
			run := runMarkerTraffic(t, level)
			assertMarkerTransited(t, run)
			assertNoMarkerInLog(t, run)
		})
	}
}

// Level 2 still logs its structural summary; content-bearing values in it
// are reduced to lengths.
func TestLog_HeaderLevelKeepsStructure(t *testing.T) {
	run := runMarkerTraffic(t, "2")
	for _, want := range []string{
		"[hdr] ", "params=", "<string len=", "role=<non-standard>",
		"Accept: application/json, <others=1>",              // a known value, and how many are not
		"Anthropic-Beta: context-1m-2025-08-07, <others=1>", // the same
		"User-Agent: <len=",                                 // an unknown client
		"X-Title: <len=",                                    // any other known header: its length
		"<other headers=",                                   // the rest: their number
		"<unknown model len=",                               // a model name no route defines
		"url=http://127.0.0.1:",                             // the upstream URL, without the query
		"model=m→real-m",                                    // a configured route, verbatim
	} {
		if !strings.Contains(run.log, want) {
			t.Errorf("level-2 log missing %q:\n%s", want, run.log)
		}
	}
}

// The inspect build's [lb] lines name the affinity key only as a short hash,
// for a header key and a first-user-message fingerprint alike.
func TestLog_AffinityKeyLoggedAsHash(t *testing.T) {
	run := runMarkerTraffic(t, "0")
	lines := regexp.MustCompile(`\[lb\] group g1 +→ lb-[ab] +\(pool=2, affinity=([^)]*)\)`).FindAllStringSubmatch(run.log, -1)
	if len(lines) != 4 {
		t.Fatalf("want 4 [lb] selection lines, got %d:\n%s", len(lines), run.log)
	}
	hash := regexp.MustCompile(`^[0-9a-f]{8}$`)
	for _, l := range lines {
		if !hash.MatchString(l[1]) {
			t.Errorf("affinity logged as %q, want an 8-hex-digit hash", l[1])
		}
	}
	for _, l := range regexp.MustCompile(`\[lb\] affinity key=(\S*)`).FindAllStringSubmatch(run.log, -1) {
		if !hash.MatchString(l[1]) {
			t.Errorf("affinity key logged as %q, want an 8-hex-digit hash", l[1])
		}
	}
}

// The upstream error body is content: it is logged only at level 3, on the
// body path, in the default build, as is the full text of an upstream error. This also proves the harness can see the
// marker when a level is allowed to log it.
func TestLog_UpstreamErrorBodyOnlyAtBodyLevel(t *testing.T) {
	run := runMarkerTraffic(t, "3")
	var found bool
	for _, line := range strings.Split(run.log, "\n") {
		if !strings.Contains(line, logMarker) {
			continue
		}
		if !strings.Contains(line, "[body] ") {
			t.Errorf("marker logged outside the body path at level 3: %s", line)
		}
		if strings.Contains(line, "upstream error body:") {
			found = true
		}
	}
	if !found {
		t.Errorf("level 3 should log the upstream error body:\n%s", run.log)
	}
	if !strings.Contains(run.log, "[body] ") || !strings.Contains(run.log, "upstream error detail: ") {
		t.Errorf("level 3 should log the full text of upstream errors on the body path:\n%s", run.log)
	}
	if !strings.Contains(run.log, "reason=malformed_MIME_header_line>") {
		t.Errorf("levels 0-2 should name a known transport failure:\n%s", run.log)
	}
}

// Level 4 logs a system prompt that the client sends as a list, as it does one
// sent as a string.
func TestLog_ContentLevelHasASystemPromptInAList(t *testing.T) {
	t.Setenv("LOG_LEVEL", "4")
	logger.Reload()
	t.Cleanup(func() { t.Setenv("LOG_LEVEL", ""); logger.Reload() })
	up := newLoginUpstream(t, nil)
	s := newCredServer(t, up.URL, "anthropic", "\n  log_level: 4", "", "")
	logged := captureLog(t)
	serveLogin(s, "/v1/messages", `{"model":"m","system":[{"type":"text","text":"Be brief."}],"messages":[]}`, nil)
	if !strings.Contains(logged.String(), "role=system | Be brief.") {
		t.Errorf("no system prompt in the log:\n%s", logged)
	}
}
