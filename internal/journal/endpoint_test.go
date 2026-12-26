package journal

import (
	"context"
	"strings"
	"testing"

	"github.com/wentbackward/hikyaku/internal/logger"
)

// A refused endpoint can hold a password. The error goes to the log, through
// this binary and through programs that embed the proxy.
func TestNew_RefusedEndpointIsNotInTheError(t *testing.T) {
	for _, endpoint := range []string{
		"http://collector:4318", "https://user:hunter2@collector:4318", "user:hunter2@collector:4318",
		"collector:4318/hunter2", "collector:4318?key=hunter2", "collector:hunter2", "collector:4318\nhunter2",
	} {
		_, err := New(endpoint)
		if err == nil {
			t.Errorf("%q is accepted", endpoint)
			continue
		}
		for _, text := range []string{err.Error(), logger.SafeErr(err)} {
			if strings.Contains(text, "hunter2") || strings.Contains(text, "collector") {
				t.Errorf("%q: the error quotes it: %s", endpoint, text)
			}
			if !strings.Contains(text, "journal.otlp_endpoint must be host:port") {
				t.Errorf("%q: the error does not say what is wrong: %s", endpoint, text)
			}
		}
	}
	for _, endpoint := range []string{"", "collector:4318", "collector", "[::1]:4318"} {
		j, err := New(endpoint)
		if err != nil {
			t.Errorf("%q: %v", endpoint, err)
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = j.Shutdown(ctx)
	}
}
