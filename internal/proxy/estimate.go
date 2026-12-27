package proxy

import "strings"

// An answer that is not read to its end has no usage, or only a part of it: the
// providers report it last. What it probably cost is then estimated, from counts
// of bytes taken as the request and the answer pass. No text is kept for it.
//
// Four letters are a token, white space is none, and digits and punctuation take
// more tokens than their length says. That is within about 10 % for English and
// for code, and further off for some other texts (docs/metrics.md).
const tokensPerImage = 1600 // an image of any size: its bytes say nothing about its tokens

// quarters are quarters of a token.
type quarters int64

// quartersPer is what each byte adds to the estimate: 1 for a letter and for
// every byte of a character that is not ASCII, 3 for a digit or punctuation.
var quartersPer = func() (per [256]quarters) {
	for i := range per {
		switch c := byte(i); {
		case c == ' ', c >= '\t' && c <= '\r':
		case c >= 0x80, c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			per[i] = 1
		default:
			per[i] = 3
		}
	}
	return per
}()

func quartersIn[T ~string | ~[]byte](text T) (n quarters) {
	for i := range len(text) {
		n += quartersPer[text[i]]
	}
	return n
}

// tokens rounds up.
func (n quarters) tokens() int64 { return int64(n+3) / 4 }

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
		prompt: t.text.tokens() + t.images*tokensPerImage, partial: t.partial,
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
	text    quarters
	images  int64
	partial bool
}

func (t *requestText) add(v interface{}) {
	switch v := v.(type) {
	case string:
		if start := v[:min(len(v), 128)]; !strings.HasPrefix(start, "data:") || !strings.Contains(start, ";base64,") {
			t.text += quartersIn(v)
		}
	case float64, int:
		t.text += 4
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
			t.text += quartersIn(k)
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
	text     quarters // with reasoning and tool calls
	reasoned bool     // the model reasoned, of which a stream need not show all
}

// addOpenAI counts one event of the OpenAI format, for all its choices.
func (o *streamedOutput) addOpenAI(evt map[string]interface{}) {
	choices, _ := evt["choices"].([]interface{})
	for _, c := range choices {
		choice, _ := c.(map[string]interface{})
		o.text += textIn(choice["text"]) // /v1/completions
		delta, _ := choice["delta"].(map[string]interface{})
		var reasoning quarters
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
				o.text += textIn(v)
			}
		}
		o.text += reasoning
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
		o.text += textIn(block["name"])
	}
	switch delta["type"] {
	case "text_delta":
		o.text += textIn(delta["text"])
	case "thinking_delta":
		o.text += textIn(delta["thinking"])
		o.reasoned = true
	case "input_json_delta":
		o.text += textIn(delta["partial_json"])
	}
}

// textIn is the estimate for the strings in v, without names and encoded data.
func textIn(v interface{}) (n quarters) {
	switch v := v.(type) {
	case string:
		return quartersIn(v)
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
