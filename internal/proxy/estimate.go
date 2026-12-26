package proxy

import "strings"

// An answer that is not read to its end has no usage, or only a part of it: the
// providers report it last. What it probably cost is then estimated, from counts
// of bytes taken as the request and the answer pass. No text is kept for it.
//
// The estimate is rough: about half too high for English prose, and up to 40 % too
// low for long numbers and random characters (docs/metrics.md).
const (
	bytesPerToken  = 3
	tokensPerImage = 1600 // an image of any size: its bytes say nothing about its tokens
)

// tokensIn is the estimate for n bytes of text, rounded up.
func tokensIn(n int64) int64 { return (n + bytesPerToken - 1) / bytesPerToken }

// requestEstimate is what is known about a request's tokens without its usage.
type requestEstimate struct {
	prompt int64
	// partial: the request holds a document, a sound or a video, whose tokens
	// cannot be told.
	partial   bool
	maxOutput int64 // the most the answer may have; 0: no limit is set
	reasons   bool  // reasoning was asked for, which an answer need not show
	noOutput  bool  // the endpoint answers without output tokens (embeddings)
}

// estimateRequest reads body as it is sent to the backend.
func estimateRequest(body map[string]interface{}, noOutput bool) requestEstimate {
	var t requestText
	t.add(body)
	e := requestEstimate{
		prompt: tokensIn(t.bytes) + t.images*tokensPerImage, partial: t.partial,
		reasons: asksToReason(body), noOutput: noOutput,
	}
	limits := []interface{}{body["max_tokens"], body["max_completion_tokens"]}
	if options, ok := body["options"].(map[string]interface{}); ok { // Ollama
		limits = append(limits, options["num_predict"])
	}
	for _, v := range limits {
		if n, _ := wholeNumber(v); n > 0 {
			e.maxOutput = int64(n)
			break
		}
	}
	if n, _ := wholeNumber(body["n"]); n > 1 { // so many answers, each up to the limit
		e.maxOutput *= int64(min(n, 128))
	}
	return e
}

// asksToReason reports whether body sets a reasoning effort or budget, or turns
// reasoning on, in any of the forms providers have for it.
func asksToReason(body map[string]interface{}) bool {
	on := func(v interface{}) bool {
		switch v := v.(type) {
		case bool:
			return v
		case string:
			return v != "" && v != "none"
		}
		n, _ := wholeNumber(v)
		return n > 0
	}
	in := func(key string) map[string]interface{} {
		m, _ := body[key].(map[string]interface{})
		return m
	}
	thinking, reasoning := in("thinking"), in("reasoning")
	return on(body["reasoning_effort"]) || on(body["think"]) ||
		thinking != nil && thinking["type"] != "disabled" ||
		on(reasoning["effort"]) || on(reasoning["max_tokens"]) || on(reasoning["enabled"]) ||
		on(in("chat_template_kwargs")["enable_thinking"]) || on(in("output_config")["effort"])
}

// requestText counts the text in a request: every key and every string, since a
// tool's schema is text to the model too, and each number of a prompt that is
// given as tokens. Encoded files are left out.
type requestText struct {
	bytes, images int64
	partial       bool
}

func (t *requestText) add(v interface{}) {
	switch v := v.(type) {
	case string:
		if start := v[:min(len(v), 128)]; !strings.HasPrefix(start, "data:") || !strings.Contains(start, ";base64,") {
			t.bytes += int64(len(v))
		}
	case float64, int:
		t.bytes += bytesPerToken
	case []interface{}:
		for _, e := range v {
			t.add(e)
		}
	case map[string]interface{}:
		switch v["type"] {
		case "image", "image_url", "input_image":
			t.images++
		case "document", "file", "input_file", "input_audio", "video", "video_url":
			t.partial = true
		}
		for k, e := range v {
			if k == "images" { // Ollama
				if images, ok := e.([]interface{}); ok {
					t.images += int64(len(images))
					continue
				}
			}
			t.bytes += int64(len(k))
			if s, ok := e.(string); ok && holdsFile[k] && isEncoded(s) {
				continue
			}
			t.add(e)
		}
	}
}

// holdsFile are the keys under which encoded files and signatures are sent.
var holdsFile = map[string]bool{"data": true, "file_data": true, "signature": true, "encrypted_content": true}

// isEncoded reports whether s begins like base64, and not like text.
func isEncoded(s string) bool {
	for _, c := range []byte(s[:min(len(s), 256)]) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9',
			c == '+', c == '/', c == '=', c == '-', c == '_', c == '\r', c == '\n':
		default:
			return false
		}
	}
	return true
}

// streamedOutput is what a stream has shown of the model's output so far.
type streamedOutput struct {
	bytes    int64 // of text, reasoning and tool calls
	reasoned bool  // the model reasoned, of which a stream need not show all
}

// addOpenAI counts one event of the OpenAI format, for all its choices.
func (o *streamedOutput) addOpenAI(evt map[string]interface{}) {
	choices, _ := evt["choices"].([]interface{})
	for _, c := range choices {
		choice, _ := c.(map[string]interface{})
		o.bytes += textIn(choice["text"]) // /v1/completions
		delta, _ := choice["delta"].(map[string]interface{})
		var reasoning int64
		for k, v := range delta {
			switch k {
			case "role":
			case "reasoning_content", "reasoning", "reasoning_details":
				// The same text under several names, from some servers.
				reasoning = max(reasoning, textIn(v))
				if details, ok := v.([]interface{}); ok && len(details) > 0 {
					o.reasoned = true
				}
			default:
				o.bytes += textIn(v)
			}
		}
		o.bytes += reasoning
		o.reasoned = o.reasoned || reasoning > 0
	}
}

// addAnthropic counts one event of the Anthropic format.
func (o *streamedOutput) addAnthropic(evt map[string]interface{}) {
	block, _ := evt["content_block"].(map[string]interface{})
	delta, _ := evt["delta"].(map[string]interface{})
	switch block["type"] {
	case "thinking", "redacted_thinking":
		o.reasoned = true
	case "tool_use", "server_tool_use":
		o.bytes += textIn(block["name"])
	}
	switch delta["type"] {
	case "text_delta":
		o.bytes += textIn(delta["text"])
	case "thinking_delta":
		o.bytes += textIn(delta["thinking"])
		o.reasoned = true
	case "input_json_delta":
		o.bytes += textIn(delta["partial_json"])
	}
}

// textIn is the length of the strings in v, without names and encoded data.
func textIn(v interface{}) (n int64) {
	switch v := v.(type) {
	case string:
		return int64(len(v))
	case []interface{}:
		for _, e := range v {
			n += textIn(e)
		}
	case map[string]interface{}:
		for k, e := range v {
			if k != "type" && k != "id" && k != "format" && !holdsFile[k] {
				n += textIn(e)
			}
		}
	}
	return n
}
