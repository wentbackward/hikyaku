package main

import (
	"bytes"
	"crypto/tls"
	"log"
	"strings"
	"testing"

	"github.com/wentbackward/hikyaku/internal/config"
)

// The gateway and the metrics listener take the minimum TLS version of the
// setting, and the log at the start names it.
func TestMinTLSVersion_ListenersAndLog(t *testing.T) {
	unset := uint16(tls.VersionTLS12)
	if config.CurrentSchema().Hardened {
		unset = tls.VersionTLS13
	}
	for setting, want := range map[string]uint16{"": unset, "1.2": tls.VersionTLS12, "1.3": tls.VersionTLS13} {
		cfg := &config.Config{}
		cfg.Server.MinTLSVersion = setting
		if got := serverTLSConfig(cfg).MinVersion; got != want {
			t.Errorf("%q: MinVersion = %x, want %x", setting, got, want)
		}

		var out bytes.Buffer
		old := log.Writer()
		log.SetOutput(&out)
		logSecurityPosture(cfg)
		log.SetOutput(old)
		if name := tls.VersionName(want); !strings.Contains(out.String(), name) {
			t.Errorf("%q: the log does not say %s: %s", setting, name, out.String())
		}
	}
}
