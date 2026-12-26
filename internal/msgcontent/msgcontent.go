// Package msgcontent reads the content of a chat message in every form the
// APIs allow: a string, a list of parts (text, images, documents, tool calls,
// tool results and types to come), or members beside "content" (OpenAI
// tool_calls, Ollama images).
package msgcontent

import "strings"

// Measure returns how much text a message's content has, in bytes without the
// white space around each text, and whether it has anything that is not text.
// A part of an unknown type is such a thing: only what is known to be empty
// may count as empty.
func Measure(msg map[string]interface{}) (text int, other bool) {
	switch content := msg["content"].(type) {
	case nil:
	case string:
		text = len(strings.TrimSpace(content))
	case []interface{}:
		for _, p := range content {
			switch part := p.(type) {
			case nil:
			case string:
				text += len(strings.TrimSpace(part))
			case map[string]interface{}:
				if part["type"] != "text" {
					other = true
					continue
				}
				t, _ := part["text"].(string)
				text += len(strings.TrimSpace(t))
			default:
				other = true
			}
		}
	default:
		other = true
	}
	if images, _ := msg["images"].([]interface{}); len(images) > 0 {
		other = true
	}
	return text, other
}

// Size returns about how many bytes of text the model reads in a message: its
// content, tool calls and tool results included. Images, other encoded files
// and signatures count as nothing, since their length says nothing about
// tokens.
func Size(msg map[string]interface{}) int {
	total := 0
	for k, v := range msg {
		if k != "role" && k != "images" {
			total += size(v)
		}
	}
	return total
}

func size(v interface{}) int {
	switch v := v.(type) {
	case string:
		if strings.HasPrefix(v, "data:") {
			return 0
		}
		return len(v)
	case []interface{}:
		total := 0
		for _, e := range v {
			total += size(e)
		}
		return total
	case map[string]interface{}:
		total := 0
		for k, e := range v {
			switch k {
			case "type", "id", "tool_use_id", "cache_control", "media_type", "signature", "url", "file_data":
				continue
			case "data": // text only in a document's text source
				if v["type"] != "text" {
					continue
				}
			}
			total += size(e)
		}
		return total
	}
	return 0
}
