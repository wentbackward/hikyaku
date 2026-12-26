//go:build !hardened

package proxy

// Inspect-only: capture is compiled out of the hardened build.

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/wentbackward/hikyaku/internal/capture"
)

// A capture file has the login neither in the request headers nor in a
// response or error that quotes it.
func TestCallerAuth_LoginInNoCapture(t *testing.T) {
	var dirs []string
	loginLeakRun(t, "0", func(s *Server) {
		dirs = append(dirs, enableCapture(t, s, 1))
		s.Capture().Arm()
	})
	var all strings.Builder
	files := 0
	for _, dir := range dirs {
		for _, f := range listCaptureFiles(t, dir) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			files++
			all.Write(data)
		}
	}
	if files != 4 { // three answers and the transport error; a refusal is not captured
		t.Errorf("%d capture files, want 4", files)
	}
	for _, want := range []string{"got Bearer [redacted]", "handshake refused for Bearer [redacted]"} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("no capture has %q; the test proves nothing", want)
		}
	}
	assertNoLogin(t, "capture", all.String())
}

// A captured stream is cut at capture.MaxResponseBytes. A login the cut goes
// through leaves no part of itself at the end of the file.
func TestCallerAuth_CaptureCutThroughTheLoginLeavesNoPart(t *testing.T) {
	up := newLoginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		const line = ": keep-alive\n\n"
		stream := strings.Repeat(line, capture.MaxResponseBytes/len(line)+1)
		stream = stream[:capture.MaxResponseBytes-len("Bearer ")-len(loginToken)/2]
		_, _ = io.WriteString(w, stream+r.Header.Get("Authorization")+"\n\n")
	})
	s := newLoginServer(t, loginSingleYAML("", up.URL, true))
	dir := enableCapture(t, s, 1)
	s.Capture().Arm()
	body := strings.Replace(loginBody, "{", `{"stream":true,`, 1)
	if rec := serveLogin(s, "/v1/messages", body, loginOnly()); rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	files := listCaptureFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("%d capture files, want 1", len(files))
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "Bearer ") {
		t.Error("the capture ends before the login; the test proves nothing")
	}
	assertNoLogin(t, "capture", string(data))
}
