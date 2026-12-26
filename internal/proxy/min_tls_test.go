package proxy

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/telemetry"
)

// server.min_tls_version is the floor towards backends in every build: a
// backend with TLS 1.2 at most is reached only when the setting allows it. Unset,
// the default build allows it and the hardened build does not.
func TestMinTLSVersion_Backend(t *testing.T) {
	backend := httptest.NewUnstartedServer(http.NotFoundHandler())
	backend.TLS = &tls.Config{MaxVersion: tls.VersionTLS12}
	backend.StartTLS()
	defer backend.Close()

	m, _, _ := telemetry.Init()
	for setting, reached := range map[string]bool{"": !config.CurrentSchema().Hardened, `min_tls_version: "1.3"`: false, `min_tls_version: "1.2"`: true} {
		cfg, err := config.Parse([]byte("server:\n  allow_plaintext: true\n  " + setting + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, backend.URL, http.NoBody)
		resp, err := New("test", "test", cfg, m, nil).OutboundTransport().RoundTrip(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("the test certificate is trusted")
		}
		// Past the version, the handshake gets as far as the certificate.
		var untrusted x509.UnknownAuthorityError
		if errors.As(err, &untrusted) != reached {
			t.Errorf("%q: %v", setting, err)
		}
	}
}
