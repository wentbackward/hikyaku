package config

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/wentbackward/hikyaku/internal/logger"
)

// validateCallerAuthorization refuses every combination in which
// forward_caller_authorization would send a caller's login somewhere it does
// not belong, send the proxy's own key as if it were a login, or send a
// request without the login.
func validateCallerAuthorization(cfg *Config) error {
	for i := range cfg.Backends {
		b := &cfg.Backends[i]
		if !b.ForwardCallerAuthorization {
			continue
		}
		id := logSafe(b.ID)
		if b.Type != "anthropic" {
			return errorf("backend %q: forward_caller_authorization requires type anthropic, got %q", id, b.Type)
		}
		if b.APIKey != "" {
			return errorf("backend %q: forward_caller_authorization and api_key are mutually exclusive: "+
				"a request carries the caller's login or the backend's own key", id)
		}
		if cfg.Server.APIKey != "" {
			return errorf("backend %q: forward_caller_authorization cannot be combined with server.api_key: "+
				"callers would send the proxy's own key to the backend", id)
		}
		if !protectsLogin(b.BaseURL) {
			return errorf("backend %q: forward_caller_authorization requires an https:// base_url "+
				"(http:// only for a loopback address), got %q", id, logger.SafeURLString(b.BaseURL))
		}
		if name := b.Headers.credentialRule(); name != "" {
			return errorf("backend %q: forward_caller_authorization cannot be combined with a headers rule "+
				"on the credential header %s", id, logSafe(name))
		}
		if g := cfg.Groups[b.Group]; g != nil {
			// The balancer keeps the key's value after the request has ended.
			if name := strings.TrimPrefix(g.Affinity.Key, "header:"); IsCredentialHeader(name) {
				return errorf("group %q: affinity.key on the credential header %s cannot be combined with "+
					"forward_caller_authorization, which its backend %q sets",
					logSafe(b.Group), logSafe(http.CanonicalHeaderKey(name)), id)
			}
		}
		for j := range cfg.Routes {
			r := &cfg.Routes[j]
			if r.Backend != b.ID && (r.BackendGroup == "" || r.BackendGroup != b.Group) {
				continue
			}
			if name := r.Headers.credentialRule(); name != "" {
				return errorf("route %q: a headers rule on the credential header %s cannot be combined with "+
					"forward_caller_authorization, which its backend %q sets", logSafe(r.VirtualModel), logSafe(name), id)
			}
		}
	}
	return nil
}

// protectsLogin reports whether requests to baseURL cannot be read on a
// network: https, or http to this machine.
func protectsLogin(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
	}
	return false
}

// credentialRule returns the canonical name of a credential header op adds,
// removes, or renames from or to, or "".
func (h HeadersOp) credentialRule() string {
	names := append([]string(nil), h.Remove...)
	for name := range h.Add {
		names = append(names, name)
	}
	for src, dst := range h.Rename {
		names = append(names, src, dst)
	}
	for _, name := range names {
		if IsCredentialHeader(name) {
			return http.CanonicalHeaderKey(name)
		}
	}
	return ""
}
