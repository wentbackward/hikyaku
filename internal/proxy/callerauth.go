package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/wentbackward/hikyaku/internal/logger"
)

// callerLogin is the caller's own Authorization value ("Bearer <token>"),
// sent on to a backend with forward_caller_authorization. It is empty for
// every other request.
type callerLogin string

const redactedLogin = "[redacted]"

// loginFrom returns the login r carries. ok is false unless there is exactly
// one Authorization value and it is a bearer token. Two other requests carry
// none: one that names Authorization in Connection, which says the header is
// not to be forwarded, and one bearerAuth accepted, whose Authorization is
// the proxy's own key (a reload can turn forwarding on while it is read).
func loginFrom(r *http.Request) (login callerLogin, ok bool) {
	if r.Context().Value(proxyKeyUsed{}) != nil {
		return "", false
	}
	for _, name := range connectionHeaders(r.Header) {
		if http.CanonicalHeaderKey(name) == "Authorization" {
			return "", false
		}
	}
	var values []string
	for k, vs := range r.Header {
		if http.CanonicalHeaderKey(k) == "Authorization" {
			values = append(values, vs...)
		}
	}
	if len(values) != 1 {
		return "", false
	}
	scheme, _, found := strings.Cut(values[0], " ")
	login = callerLogin(values[0])
	if !found || !strings.EqualFold(scheme, "Bearer") || !isBearerToken(login.token()) {
		return "", false
	}
	return login, true
}

// isBearerToken reports whether s is one token of visible ASCII: a space or a
// comma would make it several.
func isBearerToken(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' || s[i] == ',' {
			return false
		}
	}
	return s != ""
}

// token is the secret part of the login.
func (l callerLogin) token() string {
	_, token, _ := strings.Cut(string(l), " ")
	return strings.TrimSpace(token)
}

// redact returns text with the login's token replaced. A backend or a
// transport may quote the login in what it answers; the caller gets that
// answer as it is, but no log and no capture does.
func (l callerLogin) redact(text []byte) []byte {
	if l == "" {
		return text
	}
	return bytes.ReplaceAll(text, []byte(l.token()), []byte(redactedLogin))
}

func (l callerLogin) redactString(text string) string {
	if l == "" {
		return text
	}
	return strings.ReplaceAll(text, l.token(), redactedLogin)
}

// trimCut removes the start of the login's token from the end of text, which
// was cut to size before it could be redacted.
func (l callerLogin) trimCut(text string) string {
	token := l.token()
	for n := min(len(token), len(text)); n > 0; n-- {
		if strings.HasSuffix(text, token[:n]) {
			return text[:len(text)-n]
		}
	}
	return text
}

// redactErr returns err, or, when its text quotes the login, an error with
// the same text redacted. Classify err before: the result does not wrap it.
func (l callerLogin) redactErr(err error) error {
	if l == "" || !strings.Contains(err.Error(), l.token()) {
		return err
	}
	return &redactedError{msg: l.redactString(err.Error()), safe: l.redactString(logger.SafeErr(err))}
}

type redactedError struct{ msg, safe string }

func (e *redactedError) Error() string     { return e.msg }
func (e *redactedError) SafeError() string { return e.safe }

// proxyKeyUsed marks the context of a request whose Authorization is
// server.api_key, checked by bearerAuth.
type proxyKeyUsed struct{}

func withProxyKeyUsed(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), proxyKeyUsed{}, true))
}

// refuseWithoutLogin answers a request that cannot be sent to a backend with
// forward_caller_authorization, in the form of an Anthropic API error, which
// is what the client of such a backend understands.
func refuseWithoutLogin(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("WWW-Authenticate", `Bearer realm="hikyaku"`)
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "error",
		"error": map[string]string{
			"type":    "authentication_error",
			"message": "this model needs your own provider login: send exactly one Authorization: Bearer header",
		},
	})
}
