package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/journal"
	"github.com/wentbackward/hikyaku/internal/logger"
	"github.com/wentbackward/hikyaku/internal/proxy"
	"github.com/wentbackward/hikyaku/internal/telemetry"
)

// Version is set at build time via -ldflags.
var Version = "dev"

func main() {
	cfgPath := os.Getenv("CONFIG_PATH")
	if cfgPath == "" {
		cfgPath = "config.yaml"
	}

	// Banner before config so operators always see which build is running,
	// even if the config file is missing or malformed.
	logStartupBanner()

	// Apply process-level memory protections (hardened builds only; no-op
	// otherwise). Done early so protections cover the whole process lifetime.
	applyProcessHardening()

	loadOpts, err := loadOptions(os.Getenv("CONFIG_STRICT"))
	if err != nil {
		log.Fatalf("%v", err)
	}
	cfg, err := config.Load(cfgPath, loadOpts...)
	if err != nil {
		logger.BodyErr("config, detail", err)
		log.Fatalf("config: %s", configError(err))
	}
	if err := cfg.ValidateListenPolicy(); err != nil {
		logger.BodyErr("listen policy, detail", err)
		log.Fatalf("%s", configError(err))
	}
	logger.Apply(cfg.Server.LogLevel)
	logSecurityPosture(cfg)

	metrics, metricsHandler, err := telemetry.Init()
	if err != nil {
		log.Fatalf("telemetry: %v", err)
	}

	// ── Journal ───────────────────────────────────────────────────────────
	var j *journal.Journal
	if cfg.Journal.Enabled {
		var err error
		j, err = journal.New(cfg.Journal.OTLPEndpoint)
		if err != nil {
			log.Fatalf("journal: %s", logger.SafeErr(err))
		}
		log.Println("[hikyaku] journal enabled")
	}

	// ── Proxy server ───────────────────────────────────────────────────────
	proxyMux := http.NewServeMux()
	srv := proxy.New(Version, BuildMode, cfg, metrics, j)
	srv.RegisterRoutes(proxyMux)

	// ── Startup backend probes ─────────────────────────────────────────────
	// Through the server's outbound transport, so a probe reaches a backend
	// exactly as live traffic does.
	probeBackends(cfg, srv.OutboundTransport())

	proxyServer := &http.Server{
		Handler:      proxyMux,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0, // disabled — streaming responses can take minutes
		IdleTimeout:  120 * time.Second,
		TLSConfig:    serverTLSConfig(cfg), // the floor of server.min_tls_version
	}
	proxyServer.RegisterOnShutdown(srv.EndAbandoned)

	// ── Metrics server ─────────────────────────────────────────────────────
	var metricsServer *http.Server
	if cfg.Telemetry.Prometheus.Enabled {
		metricsMux := http.NewServeMux()
		metricsMux.Handle(cfg.Telemetry.Prometheus.Path, metricsHandler)
		metricsServer = &http.Server{
			Handler:     metricsMux,
			ReadTimeout: 5 * time.Second,
			TLSConfig:   serverTLSConfig(cfg),
		}
	}

	// ── Start ──────────────────────────────────────────────────────────────
	// Both listeners are bound before either serves, so a port 0 is resolved
	// and the logged address is the one clients reach.
	proxyLn, metricsLn, err := bindListeners(cfg, net.Listen)
	if err != nil {
		log.Fatalf("%v", err)
	}
	go serve("proxy server", metrics.PanicRecovered, func() error {
		tls := cfg.Server.TLS
		addr := boundAddr(cfg.Server.Host, proxyLn)
		if tls.Cert != "" && tls.Key != "" {
			log.Printf("[hikyaku] listening on %s (TLS)", addr)
			return proxyServer.ServeTLS(proxyLn, tls.Cert, tls.Key)
		}
		// Validated earlier: allow_plaintext must be true to reach here.
		log.Printf("[hikyaku] listening on %s (PLAINTEXT — allow_plaintext: true)", addr)
		return proxyServer.Serve(proxyLn)
	})

	if metricsServer != nil {
		go serve("metrics server", metrics.PanicRecovered, func() error {
			mt := cfg.Telemetry.Prometheus.TLS
			addr := boundAddr(cfg.Telemetry.Prometheus.Host, metricsLn)
			if mt.Cert != "" && mt.Key != "" {
				log.Printf("[hikyaku] metrics on %s%s (TLS)", addr, cfg.Telemetry.Prometheus.Path)
				return metricsServer.ServeTLS(metricsLn, mt.Cert, mt.Key)
			}
			log.Printf("[hikyaku] metrics on %s%s", addr, cfg.Telemetry.Prometheus.Path)
			return metricsServer.Serve(metricsLn)
		})
	}

	// ── Signal handling ────────────────────────────────────────────────────
	quit := make(chan os.Signal, 1)
	hup := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	signal.Notify(hup, syscall.SIGHUP)

	go onSignal(hup, "reload", metrics.PanicRecovered, func() {
		log.Println("[hikyaku] SIGHUP received — reloading config")
		newCfg, err := config.Load(cfgPath, loadOpts...)
		switch {
		case err != nil:
			log.Printf("[hikyaku] config reload failed: %s (keeping old config)", configError(err))
			logger.BodyErr("[hikyaku] config reload failed, detail", err)
			logger.Apply(srv.Config().Server.LogLevel)
		default:
			// ApplyConfig enforces the TLS policy on reload too, and
			// refuses a change to a field only a restart applies (listen
			// address, TLS files, metrics listener, journal, ...) rather
			// than run a config other than the file's.
			if perr := srv.ApplyConfig(newCfg); perr != nil {
				log.Printf("[hikyaku] config reload rejected: %s (keeping old config)", configError(perr))
				logger.BodyErr("[hikyaku] config reload rejected, detail", perr)
				logger.Apply(srv.Config().Server.LogLevel)
			} else {
				logger.Apply(newCfg.Server.LogLevel)
			}
		}
		probeBackends(srv.Config(), srv.OutboundTransport())
	})

	// Installs SIGUSR1 handler for the capture feature in debug builds;
	// no-op in hardened builds (see buildmode_debug.go / buildmode_hardened.go).
	installCaptureSignal(srv, metrics.PanicRecovered)

	<-quit

	log.Println("[hikyaku] shutting down...")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := proxyServer.Shutdown(ctx); err != nil {
		log.Printf("[hikyaku] proxy shutdown: %v", err)
	}
	if srv.Balancer() != nil {
		srv.Balancer().Stop()
	}
	if metricsServer != nil {
		if err := metricsServer.Shutdown(ctx); err != nil {
			log.Printf("[hikyaku] metrics shutdown: %v", err)
		}
	}
	if j != nil {
		if err := j.Shutdown(ctx); err != nil {
			log.Printf("[hikyaku] journal shutdown: %v", err)
		}
	}
}

type vmodel struct {
	virtual string
	real    string
}

// maxProbeModelsBytes caps the /models answer the startup probe reads, in
// decoded bytes. The largest public model lists (aggregators listing hundreds
// of models with metadata) are about 1 MiB; 8 MiB is far above them.
const maxProbeModelsBytes = 8 << 20

// probeBackends checks each configured backend at startup, logs its status
// and the virtual models that map to it. Probes go through rt, the server's
// outbound transport, and carry only the backend's own credential.
func probeBackends(cfg *config.Config, rt http.RoundTripper) {
	// Build backend → virtual models index
	byBackend := make(map[string][]vmodel, len(cfg.Backends))
	for i := range cfg.Routes {
		r := &cfg.Routes[i]
		if r.AutoRoute != nil {
			continue
		}
		byBackend[r.Backend] = append(byBackend[r.Backend], vmodel{r.VirtualModel, r.RealModelText()})
	}

	client := &http.Client{
		Timeout:       10 * time.Second,
		Transport:     rt,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	for i := range cfg.Backends {
		b := &cfg.Backends[i]
		if b.SkipProbe {
			log.Printf("[probe] backend %-12s SKIPPED (skip_probe: true)", b.ID)
			logVirtualModels(byBackend[b.ID])
			continue
		}

		base, err := url.Parse(b.BaseURL)
		if err != nil {
			log.Printf("[probe] backend %-12s ERROR parsing URL: %s", b.ID, logger.SafeErr(err))
			continue
		}
		probeURL := base.ResolveReference(&url.URL{Path: "models"}).String()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, probeURL, http.NoBody)
		if err != nil {
			log.Printf("[probe] backend %-12s ERROR building request: %s", b.ID, logger.SafeErr(err))
			continue
		}
		b.SetCredential(req.Header)

		resp, err := client.Do(req)
		if err != nil {
			err = logger.RequestErr(b.BaseURL, err)
			log.Printf("[probe] backend %-12s UNREACHABLE: %s", b.ID, logger.SafeErr(err))
			logger.BodyErr("[probe] backend "+b.ID+" UNREACHABLE, detail", err)
			logVirtualModels(byBackend[b.ID])
			continue
		}

		if resp.StatusCode == http.StatusNotFound {
			_ = resp.Body.Close()
			log.Printf("[probe] backend %-12s OK  (no /models endpoint)", b.ID)
			logVirtualModels(byBackend[b.ID])
			continue
		}

		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			log.Printf("[probe] backend %-12s HTTP %d", b.ID, resp.StatusCode)
			logVirtualModels(byBackend[b.ID])
			continue
		}

		// Decoded bytes (the transport decodes a gzip answer it asked for),
		// capped so a compressed bomb stops at maxProbeModelsBytes.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxProbeModelsBytes+1))
		_ = resp.Body.Close()
		if len(body) > maxProbeModelsBytes {
			log.Printf("[probe] backend %-12s OK  (model list over %d bytes, not read)", b.ID, maxProbeModelsBytes)
			logVirtualModels(byBackend[b.ID])
			continue
		}
		var result struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		upstreamModels := []string{}
		if json.Unmarshal(body, &result) == nil {
			for _, m := range result.Data {
				upstreamModels = append(upstreamModels, logModelID(m.ID))
			}
		}

		log.Printf("[probe] backend %-12s OK  upstream models: %v", b.ID, upstreamModels)
		logVirtualModels(byBackend[b.ID])
	}
}

func logVirtualModels(vmodels []vmodel) {
	for _, vm := range vmodels {
		log.Printf("[probe]   → %-30s (real: %s)", vm.virtual, vm.real)
	}
}

// configError renders a config load, validation or reload error for the log
// (logger.SafeErr): config errors render without their values, which may be
// secrets typed into the wrong field, and YAML errors keep only the line,
// column and YAML type. The full text is on the body path (logger.BodyErr).
func configError(err error) string { return logger.SafeErr(err) }

// maxLogModelID caps an upstream model id on the probe line.
const maxLogModelID = 128

// logModelID renders a model id from a backend's /models reply, which is
// upstream-supplied text: as is when it is a short token, otherwise its
// length (logger.SafeToken).
func logModelID(id string) string { return logger.SafeToken(id, maxLogModelID) }
