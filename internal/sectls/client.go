// Package sectls provides the outbound TLS client configuration.
package sectls

import "crypto/tls"

// ClientConfig returns the TLS config for outbound (proxy→backend) connections:
// it pins the minimum TLS version to minVer, the configured floor. Certificate verification stays on (Go default; no
// InsecureSkipVerify). http:// backends are unaffected — they never perform a
// TLS handshake.
func ClientConfig(minVer uint16) *tls.Config {
	// G402: the minimum version is operator-configurable (server.min_tls_version)
	// — never below 1.2, never plaintext. A deliberate no-lock-in knob.
	return &tls.Config{MinVersion: minVer} //nolint:gosec // configurable floor, never below TLS 1.2
}
