package balancer

import (
	"bytes"
	"compress/gzip"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// gzipServer answers every request with body gzip-compressed, the way a
// backend answers a client that offers gzip (Go's transport offers it and
// decodes the answer transparently).
func gzipServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	_, _ = zw.Write([]byte(body))
	_ = zw.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(buf.Bytes())
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A /metrics scrape is capped in decoded bytes: a gzip bomb over
// maxScrapeBytes fails the scrape without being read to its end, and a
// scrape of exactly the cap is returned whole.
func TestScrapeMetrics_DecodedSizeCapped(t *testing.T) {
	hc := &hcClient{transport: http.DefaultTransport.(*http.Transport).Clone()}

	bomb := gzipServer(t, strings.Repeat("#", maxScrapeBytes+1))
	if _, err := hc.scrapeMetrics(bomb.URL+"/metrics", 5*time.Second); !errors.Is(err, errScrapeTooLarge) {
		t.Errorf("scrape over the cap: err = %v, want errScrapeTooLarge", err)
	}

	atCap := gzipServer(t, strings.Repeat("#", maxScrapeBytes))
	body, err := hc.scrapeMetrics(atCap.URL+"/metrics", 5*time.Second)
	if err != nil || len(body) != maxScrapeBytes {
		t.Errorf("scrape of exactly the cap: %d bytes, err %v; want %d, nil", len(body), err, maxScrapeBytes)
	}
}

func TestScrapeTooLargeError_IsSafe(t *testing.T) {
	if got := errScrapeTooLarge.SafeError(); got != "metrics scrape exceeds 16777216 bytes" {
		t.Errorf("SafeError = %q", got)
	}
}

// Whatever the path of a probe is, the request goes to the host of base_url,
// which its user part is meant for.
func TestResolveProbeURL_StaysAtTheBaseURL(t *testing.T) {
	bases := []string{"http://u:p@host:9000", "https://token@host", "http://u:p@host:9000/v1", "http://host/v1/", "http://[::1]:9"}
	parts := []string{"@", ":", "/", "//", "other", "80", ".", "..", "?", "#", "%", "%2f", "http", "user", " ", "\\", "[", "]", "\n", "é", "x"}
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		var path strings.Builder
		for range rnd.IntN(8) {
			path.WriteString(parts[rnd.IntN(len(parts))])
		}
		base := bases[rnd.IntN(len(bases))]
		want, _ := url.Parse(base)
		to := resolveProbeURL(base, path.String())
		got, err := url.Parse(to)
		if err != nil {
			t.Fatalf("%q and %q: %v", base, path.String(), err)
		}
		if got.Scheme != want.Scheme || got.Host != want.Host || got.User.String() != want.User.String() {
			t.Fatalf("%q and %q make %q", base, path.String(), to)
		}
	}
	// An address that is none gets nothing put behind it.
	if to := resolveProbeURL("http://u:p@host:port", "x@other/y"); strings.Contains(to, "other") {
		t.Errorf("an address that does not parse makes %q", to)
	}
}

func TestResolveProbeURL_JoinsPaths(t *testing.T) {
	for _, c := range [][3]string{
		{"http://host/v1", "models", "http://host/models"},
		{"http://host/v1/", "models", "http://host/v1/models"},
		{"http://host", "models", "http://host/models"},
		{"http://host/v1", "/health?full=1", "http://host/health?full=1"},
		{"http://host/v1", "/a%2Fb", "http://host/a%2Fb"},
		{"http://host/v1/", "../up", "http://host/up"},
	} {
		if got := resolveProbeURL(c[0], c[1]); got != c[2] {
			t.Errorf("%s and %s make %s, want %s", c[0], c[1], got, c[2])
		}
	}
}
