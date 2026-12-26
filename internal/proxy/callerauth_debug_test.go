//go:build !hardened

package proxy

// Inspect-only: capture is compiled out of the hardened build.

import (
	"os"
	"strings"
	"testing"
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
