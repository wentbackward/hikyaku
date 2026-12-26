//go:build !hardened

package proxy

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/wentbackward/hikyaku/internal/capture"
)

// Capture is a debugging aid: a filter that panics records nothing (it did
// not admit the request) and the request is served.
func TestContain_CaptureFilterPanicRecordsNothingAndServes(t *testing.T) {
	folder := t.TempDir()
	c, err := capture.New(capture.Config{Enabled: true, OutputFolder: folder, MaxMessages: 5})
	if err != nil {
		t.Fatal(err)
	}
	lane := encodingLanes[0]
	p := newContainProxy(t, lane, 30, func(*http.Request) (*http.Response, error) {
		return laneAnswer(lane, strings.NewReader(lane.payload)), nil
	})
	st := *p.srv.state.Load()
	st.capture = c
	p.srv.state.Store(&st)
	c.ArmWith(5, func(capture.Request) bool { panic(panicText) })

	if status, _, err := p.send(t, lane); status != http.StatusOK || err != nil {
		t.Errorf("status %d, error %v", status, err)
	}
	p.checkSettled(t, true)
	if got := p.recovered(t, "capture"); got != 1 {
		t.Errorf("recovered panics counted: %d, want 1", got)
	}
	if files, _ := os.ReadDir(folder); len(files) != 0 {
		t.Errorf("captured %v", files)
	}
}
