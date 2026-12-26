package proxy

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"slices"
)

// isStream reports whether resp is a stream of events (SSE, or Ollama's JSON
// lines) and not one JSON object. A provider can answer in another form than it
// was asked for, and the tokens are counted only by the parser of the form that
// came.
//
// The lane's own stream type in Content-Type decides. With any other label, or
// none, the start of the body does: servers exist that label streams as JSON or
// text. What cannot be told either way is what was asked for. resp.Body is
// replaced by one that begins with the bytes read here.
func isStream(resp *http.Response, backendType string, asked bool) bool {
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	form := sseForm
	streamTypes := []string{"text/event-stream"}
	if backendType == "ollama" {
		form = jsonLinesForm
		streamTypes = []string{"application/x-ndjson", "application/ndjson"}
	}
	if slices.Contains(streamTypes, mediaType) {
		return true
	}
	body := &startedBody{ReadCloser: resp.Body}
	resp.Body = body
	for {
		stream, known := form(bytes.TrimLeft(body.start, " \t\r\n"), asked)
		if known {
			return stream
		}
		if !body.readMore() {
			return asked
		}
	}
}

// sseForm tells an event stream from a JSON object by the start of the body,
// which has no leading white space. known is false when more of it is needed.
func sseForm(start []byte, asked bool) (stream, known bool) {
	switch {
	case len(start) == 0:
		return false, false
	case start[0] == '{' || start[0] == '[':
		return false, true
	case asked:
		return true, true
	}
	for _, field := range []string{":", "data:", "event:", "id:", "retry:"} {
		if bytes.HasPrefix(start, []byte(field)) {
			return true, true
		}
	}
	return false, len(start) >= len("event:")
}

// jsonLinesForm does the same for Ollama, where both forms begin with an
// object. A line of a stream holds a whole object, so an object that goes on in
// the next line is no stream. One object in one line is read as a stream of one
// line if a stream was asked for. If none was, the answer is read whole, and
// extractNonStreamingUsage finds the last of several objects.
func jsonLinesForm(start []byte, asked bool) (stream, known bool) {
	if !asked {
		return false, true
	}
	if len(start) == 0 {
		return false, false
	}
	if start[0] != '{' {
		return true, true
	}
	rest := bytes.TrimLeft(start[1:], " \t")
	if len(rest) == 0 {
		return false, false
	}
	return rest[0] != '\n' && rest[0] != '\r', true
}

// maxStartBytes is how much of a body is read to learn its form. Providers send
// white space to keep a connection open while the model works.
const maxStartBytes = 4096

// startedBody is a response body of which the start has been read already.
type startedBody struct {
	io.ReadCloser
	start []byte
	err   error // of the read that ended the start; returned after it
}

// readMore adds to the start, and reports whether it can do so again.
func (b *startedBody) readMore() bool {
	if b.err != nil || len(b.start) >= maxStartBytes {
		return false
	}
	buf := make([]byte, 512)
	n, err := b.ReadCloser.Read(buf)
	b.start, b.err = append(b.start, buf[:n]...), err
	return true
}

func (b *startedBody) Read(p []byte) (int, error) {
	if len(b.start) > 0 {
		n := copy(p, b.start)
		b.start = b.start[n:]
		return n, nil
	}
	if b.err != nil {
		return 0, b.err
	}
	return b.ReadCloser.Read(p)
}
