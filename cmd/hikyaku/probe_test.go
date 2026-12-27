package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/logger"
)

// probeModels runs probeBackends against one backend whose /models answer
// is body, gzip-compressed, and returns what it logged.
func probeModels(t *testing.T, body string) string {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	_, _ = zw.Write([]byte(body))
	_ = zw.Close()
	be := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(buf.Bytes())
	}))
	t.Cleanup(be.Close)
	cfg, err := config.Parse(fmt.Appendf(nil, "backends:\n  - id: be\n    type: openai\n    base_url: %q\n", be.URL+"/v1/"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(prev) })
	probeBackends(cfg, http.DefaultTransport.(*http.Transport).Clone())
	return out.String()
}

// The startup probe reads the /models answer in decoded bytes up to
// maxProbeModelsBytes: a gzip bomb is reported as an unread list, a list of
// exactly the cap is read and its model ids logged.
func TestProbeBackends_ModelListCapped(t *testing.T) {
	list := func(n int) string { // a model list of exactly n bytes
		const head, tail = `{"data":[{"id":"model-x"}],"pad":"`, `"}`
		return head + strings.Repeat("x", n-len(head)-len(tail)) + tail
	}
	if got := probeModels(t, list(maxProbeModelsBytes+1)); !strings.Contains(got, fmt.Sprintf("OK  (model list over %d bytes, not read)", maxProbeModelsBytes)) {
		t.Errorf("over the cap, the probe logged:\n%s", got)
	}
	if got := probeModels(t, list(maxProbeModelsBytes)); !strings.Contains(got, "upstream models: [model-x]") {
		t.Errorf("at the cap, the probe logged:\n%s", got)
	}
}

// The startup probe of a backend that forwards the caller's login has no
// login to send: it goes out without any credential, and the provider's 401
// is only logged.
func TestProbeBackends_ForwardCallerAuthorizationSendsNoCredential(t *testing.T) {
	probes := make(chan http.Header, 1)
	be := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probes <- r.Header.Clone()
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer be.Close()
	cfg, err := config.Parse(fmt.Appendf(nil,
		"backends:\n  - {id: be, type: anthropic, base_url: %q, forward_caller_authorization: true}\n", be.URL+"/v1/"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(prev)
	probeBackends(cfg, http.DefaultTransport.(*http.Transport).Clone())
	if len(probes) != 1 {
		t.Fatalf("%d probes arrived, want 1", len(probes))
	}
	h := <-probes
	for _, name := range config.CredentialHeaders() {
		if v := h.Values(name); len(v) != 0 {
			t.Errorf("the probe sent %s: %q", name, v)
		}
	}
	if !strings.Contains(out.String(), "HTTP 401") {
		t.Errorf("the probe logged:\n%s", out.String())
	}
}

type noHost struct{}

func (noHost) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: req.URL.Hostname(), IsNotFound: true}}
}

// The startup probe of a backend that is down logs no part of the login in its
// base_url, at any level.
func TestProbeBackends_LogsNoLoginOfABaseURL(t *testing.T) {
	for _, login := range []string{
		"SECRETUSER:SECRETPASS", "SECRETTOKEN", "SECRET/SECRETREST", "SECRET?SECRETREST", "SECRETUSER:SECRETPASS/SECRETREST",
	} {
		for _, level := range []string{"0", "3"} {
			t.Run(login+" "+level, func(t *testing.T) {
				t.Cleanup(logger.Reload)
				t.Setenv("LOG_LEVEL", level)
				logger.Reload()
				cfg, err := config.Parse(fmt.Appendf(nil, "backends:\n  - {id: be, type: openai, base_url: %q}\n", "http://"+login+"@h.example/v1/"))
				if err != nil {
					t.Fatal(err)
				}
				var out bytes.Buffer
				prev := log.Writer()
				log.SetOutput(&out)
				defer log.SetOutput(prev)
				probeBackends(cfg, noHost{})
				if got := out.String(); strings.Contains(got, "SECRET") || !strings.Contains(got, "backend be ") {
					t.Errorf("the probe logged:\n%s", got)
				}
			})
		}
	}
}
