// Package proxy contains the HTTP proxy server.
// This file implements the pre-routing request defender: zero-content
// detection. In-stream loop detection runs on the response side (streamloop.go).
package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
func (s *Server) refuseZeroContent(ctx context.Context, w http.ResponseWriter, rid, protocol, models string, cfg *config.Config, route *config.Route, body map[string]interface{}, stream bool) bool {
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
	model, _ := body["model"].(string)
	contentType, answer := minimalAnswer(protocol, model, stream, time.Now())
	w.Header().Set("Content-Type", contentType)
	_, _ = io.WriteString(w, answer)
	return true
}

// minimalAnswer is an empty answer of the caller's API, ended as if there had
// been no room for more. model is the name the caller asked for.
func minimalAnswer(protocol, model string, stream bool, now time.Time) (contentType, answer string) {
	quoted, _ := json.Marshal(model)
	switch protocol {
	case "anthropic":
		message := func(stopReason string) string {
			return fmt.Sprintf(`{"id":"msg_def_zero_content","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":%s,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0}}`,
				quoted, stopReason)
		}
		if !stream {
			return "application/json", message(`"max_tokens"`)
		}
		return "text/event-stream", "event: message_start\n" +
			`data: {"type":"message_start","message":` + message("null") + "}\n\n" +
			"event: message_delta\n" +
			`data: {"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null},"usage":{"output_tokens":0}}` + "\n\n" +
			"event: message_stop\n" +
			`data: {"type":"message_stop"}` + "\n\n"
	case "ollama":
		answer = fmt.Sprintf(`{"model":%s,"created_at":%q,"message":{"role":"assistant","content":""},"done":true,"done_reason":"length","total_duration":0,"load_duration":0,"prompt_eval_count":0,"prompt_eval_duration":0,"eval_count":0,"eval_duration":0}`,
			quoted, now.UTC().Format(time.RFC3339))
		if stream {
			return "application/x-ndjson", answer + "\n"
		}
		return "application/json", answer
	default:
		object := func(kind, choice, rest string) string {
			return fmt.Sprintf(`{"id":"def-zero-content","object":%q,"created":%d,"model":%s,"choices":[{"index":0,%s}]%s}`,
				kind, now.Unix(), quoted, choice, rest)
		}
		if !stream {
			return "application/json", object("chat.completion", `"message":{"role":"assistant","content":""},"finish_reason":"length"`,
				`,"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`)
		}
		return "text/event-stream", "data: " + object("chat.completion.chunk", `"delta":{"role":"assistant","content":""},"finish_reason":null`, "") + "\n\n" +
			"data: " + object("chat.completion.chunk", `"delta":{},"finish_reason":"length"`, "") + "\n\n" +
			"data: [DONE]\n\n"
	}
}
