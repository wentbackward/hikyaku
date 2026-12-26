// Package proxy contains the HTTP proxy server.
// This file implements the pre-routing request defender: zero-content
// detection. In-stream loop detection runs on the response side (streamloop.go).
package proxy

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/msgcontent"
)

const zeroContentMessage = "request blocked: the last user message is empty or too short for a request of this size (zero_content_detection)"

// lastUserMessage returns the last message with role user, nil without one.
func lastUserMessage(body map[string]interface{}) map[string]interface{} {
	msgs, _ := body["messages"].([]interface{})
	for i := len(msgs) - 1; i >= 0; i-- {
		if msg, ok := msgs[i].(map[string]interface{}); ok && msg["role"] == "user" {
			return msg
		}
	}
	return nil
}

// refuseZeroContent answers a large request whose last user message has next
// to nothing in it, by zero_content_detection of the route, and reports
// whether it did. models is the request's model pair, safe to log.
func (s *Server) refuseZeroContent(ctx context.Context, w http.ResponseWriter, rid, protocol, models string, cfg *config.Config, route *config.Route, body map[string]interface{}) bool {
	zc := cfg.GetZeroContentDetection(route)
	if !zc.Enabled || (zc.Action != "refuse_400" && zc.Action != "inject_minimal_response") {
		return false
	}
	msg := lastUserMessage(body)
	if msg == nil {
		return false
	}
	text, other := msgcontent.Measure(msg)
	if other || text >= zc.MinUserContentChars {
		return false
	}
	size := estimateTokens(body)
	if size < zc.MinTotalInputTokens {
		return false
	}

	log.Printf("[proxy] [%s] zero_content_detection: action=%s model=%s user_content=%d (minimum %d bytes) messages=%d tokens (limit %d)",
		rid, zc.Action, models, text, zc.MinUserContentChars, size, zc.MinTotalInputTokens)
	label := unroutedLoopRoute
	if route != nil {
		label = route.VirtualModel // canonical name, not an alias
	}
	if s.metrics != nil {
		s.metrics.ZeroContentBlocked.Add(ctx, 1, metric.WithAttributes(attribute.String("route", label)))
	}

	w.Header().Set("X-hikyaku-defender", "zero_content_blocked")
	if zc.Action == "refuse_400" {
		protocolError(w, protocol, "defender", zeroContentMessage, http.StatusBadRequest)
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"id":"def-zero-content","object":"chat.completion","created":%d,"model":"","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"length"}]}`, time.Now().Unix())
	return true
}
