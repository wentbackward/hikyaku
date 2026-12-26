package proxy

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"slices"
)

// A provider can answer with a stream of events (SSE, or Ollama's JSON lines) or
// with one JSON object, and in another form than it was asked for. The tokens are
// counted only by the parser of the form that came. The start of the body tells
// the form, not the Content-Type: servers exist that label either as the other.
//
//   - If a stream was asked for, the headers do not wait for the body, and
//     answerParser finds out while the bytes pass.
//   - If none was, startsAsStream looks before the headers are sent: an object is
//     then read whole, and a stream is passed on as it comes.

// maxStartBytes is how much of a body is looked at to learn its form, after what
// trimStart takes away.
const maxStartBytes = 4096

const byteOrderMark = "\ufeff"

// trimStart takes away the white space that providers send to keep a connection
// open while the model works, and a byte order mark. No parser reads the mark.
func trimStart(b []byte) []byte {
	const blank = " \t\r\n"
	b = bytes.TrimPrefix(bytes.TrimLeft(b, blank), []byte(byteOrderMark))
	return bytes.TrimLeft(b, blank)
}

// answerForm tells a stream from one object by the start of the body, after
// trimStart. known is false when more of it is needed. expected says
// that a stream was asked for or is what the Content-Type says.
func answerForm(backendType string, start []byte, expected bool) (stream, known bool) {
	if len(start) < len(byteOrderMark) && bytes.HasPrefix([]byte(byteOrderMark), start) {
		return false, false // nothing yet, or a part of the mark
	}
	if backendType == "ollama" {
		return jsonLinesForm(start)
	}
	switch {
	case start[0] == '{' || start[0] == '[':
		return false, true
	case expected:
		return true, true
	}
	for _, field := range []string{":", "data:", "event:", "id:", "retry:"} {
		if bytes.HasPrefix(start, []byte(field)) {
			return true, true
		}
	}
	return false, len(start) >= len("event:")
}

// jsonLinesForm is answerForm for Ollama, where both forms begin with an object.
// A line of a stream holds a whole object, so an object that goes on in the next
// line is no stream. One object in one line is read as a stream of one line.
func jsonLinesForm(start []byte) (stream, known bool) {
	if start[0] != '{' {
		return true, true
	}
	rest := bytes.TrimLeft(start[1:], " \t")
	if len(rest) == 0 {
		return false, false
	}
	return rest[0] != '\n' && rest[0] != '\r', true
}

// startsAsStream reports whether resp, for which no stream was asked, is one.
// What the start does not tell, the Content-Type does. resp.Body is replaced by a
// body that begins with the bytes read here.
//
// An Ollama answer without the label of a stream is taken for one object:
// extractNonStreamingUsage also finds the last of several.
func startsAsStream(resp *http.Response, backendType string) bool {
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	streamTypes := []string{"text/event-stream"}
	if backendType == "ollama" {
		streamTypes = []string{"application/x-ndjson", "application/ndjson"}
	}
	labeled := slices.Contains(streamTypes, mediaType)
	if backendType == "ollama" && !labeled {
		return false
	}
	body := &startedBody{ReadCloser: resp.Body}
	resp.Body = body
	skip := 0 // what trimStart takes away, counted once: there can be much of it
	for {
		skip = len(body.start) - len(trimStart(body.start[skip:]))
		start := body.start[skip:]
		if stream, known := answerForm(backendType, start, labeled); known {
			return stream
		}
		if len(start) >= maxStartBytes || !body.readMore() {
			return labeled
		}
	}
}

// answerParser is the parser of an answer that is passed on as it comes. It hands
// a stream to the lane's parser. An object it collects, up to the body cap, and
// reads at the end like any answer in one piece.
type answerParser struct {
	streamParser // of a stream
	backendType  string
	// readObject returns what an object says about usage, and records it.
	readObject func(data []byte) (usageCounts, string)

	start    []byte // passed on, but not enough to tell the form
	known    bool
	isObject bool
	object   []byte
	counts   usageCounts
	answered string
}

func (p *answerParser) feed(in []byte) (forward int, abortTail []byte) {
	switch {
	case p.isObject:
		p.object = append(p.object, in...)
		return len(in), nil
	case p.known:
		return p.streamParser.feed(in)
	}
	before := len(p.start)
	p.start = append(p.start, in...)
	trimmed := len(p.start)
	p.start = trimStart(p.start)
	trimmed -= len(p.start)
	stream, known := answerForm(p.backendType, p.start, true)
	if !known && len(p.start) < maxStartBytes {
		return len(in), nil
	}
	p.known, p.isObject = true, known && !stream
	start := p.start
	p.start = nil
	if p.isObject {
		p.object = start
		return len(in), nil
	}
	// The lane's parser counts from the start, of which a part was passed on.
	n, abortTail := p.streamParser.feed(start)
	return max(0, trimmed+n-before), abortTail
}

func (p *answerParser) recordFinal() {
	p.streamParser.recordFinal() // also ends the loop guard
	if p.isObject {
		p.counts, p.answered = p.readObject(p.object)
	}
}

func (p *answerParser) usage() usageCounts {
	if p.isObject {
		return p.counts
	}
	return p.streamParser.usage()
}

func (p *answerParser) answeredModel() string {
	if p.isObject {
		return p.answered
	}
	return p.streamParser.answeredModel()
}

// startedBody is a response body of which the start has been read already.
type startedBody struct {
	io.ReadCloser
	start []byte
	err   error // of the read that ended the start; returned after it
}

// readMore adds to the start, and reports whether it could.
func (b *startedBody) readMore() bool {
	if b.err != nil {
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
