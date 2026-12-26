//go:build !hardened

package config

import (
	"crypto/tls"
	"testing"
)

func TestInspectListenPolicy_NoOp(t *testing.T) {
	c := &Config{}
	c.Server.AllowPlaintext = true
	if err := hardenedListenPolicy(c, listenPolicy{}); err != nil {
		t.Errorf("inspect build hardenedListenPolicy should be a no-op, got %v", err)
	}
}

// Without the setting an upgrade cuts off no client or backend; a value that is
// set holds.
func TestMinTLS_Inspect(t *testing.T) {
	for setting, want := range map[string]uint16{"": tls.VersionTLS12, "1.2": tls.VersionTLS12, "1.3": tls.VersionTLS13} {
		c := &Config{}
		c.Server.MinTLSVersion = setting
		if got := c.MinTLS(); got != want {
			t.Errorf("%q: MinTLS = %x, want %x", setting, got, want)
		}
	}
}
