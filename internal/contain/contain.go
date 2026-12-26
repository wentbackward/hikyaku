// Package contain keeps a panic inside the piece of work it happened in, so
// that one fault ends one request, one probe or one reload and never the
// process.
//
// It is a boundary, not a fix: every recovered panic is logged with the place
// it came from and counted, and the caller must drop whatever the work left
// half done. Work that may not be lost silently (access control, metering)
// must be refused by the caller when Do reports false.
//
// Not every fault can be contained. The Go runtime ends the process on an
// unrecoverable error (a concurrent map write, a stack overflow, memory
// exhaustion), and a panic on a goroutine that does not run through this
// package ends it too.
package contain

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/wentbackward/hikyaku/internal/logger"
)

// Count is told where each recovered panic happened. nil counts nothing.
type Count func(where string)

// Do runs f and reports whether it returned. If f panics, the panic is
// logged and counted under where, a fixed name for the piece of work, and Do
// returns false.
func Do(where string, count Count, f func()) (ok bool) {
	defer func() {
		if v := recover(); v != nil {
			report(where, count, v)
		}
	}()
	f()
	return true
}

// DoInRequest is Do for work on a request's own goroutine: a panic with
// http.ErrAbortHandler, which is how a handler ends its request on purpose,
// passes through, neither logged nor counted.
func DoInRequest(where string, count Count, f func()) (ok bool) {
	defer func() {
		v := recover()
		if v == nil {
			return
		}
		if err, isErr := v.(error); isErr && errors.Is(err, http.ErrAbortHandler) {
			panic(v)
		}
		report(where, count, v)
	}()
	f()
	return true
}

// maxFrames bounds the logged stack.
const maxFrames = 32

// report logs and counts a recovered panic. The deferred function that
// recovered it calls this directly, so the panicking frames are still on the
// stack.
func report(where string, count Count, v any) {
	pcs := make([]uintptr, maxFrames)
	pcs = pcs[:runtime.Callers(3, pcs)] // skip Callers, report and the deferred function
	log.Printf("[panic] recovered in %s: %s at %s", where, render(v), stack(pcs))
	if count != nil {
		count(where)
	}
}

// render describes a panic's value without text that may quote a request: a
// runtime error (an index, a nil map, a failed type assertion) names only
// numbers and types; any other error is rendered by logger.SafeErr; anything
// else is its type, and a string's length.
func render(v any) (s string) {
	// The value's own Error method may panic too (a nil pointer's, say).
	defer func() {
		if recover() != nil {
			s = fmt.Sprintf("<%T>", v)
		}
	}()
	switch v := v.(type) {
	case runtime.Error:
		return v.Error()
	case error:
		return logger.SafeErr(v)
	case string:
		return fmt.Sprintf("<string len=%d>", len(v))
	default:
		return fmt.Sprintf("<%T>", v)
	}
}

// stack renders the frames as "function (file:line)", innermost first and
// without the runtime's own. Unlike debug.Stack it has no argument values.
func stack(pcs []uintptr) string {
	var b strings.Builder
	frames := runtime.CallersFrames(pcs)
	for {
		f, more := frames.Next()
		if f.Function != "" && !strings.HasPrefix(f.Function, "runtime.") {
			if b.Len() > 0 {
				b.WriteString(" < ")
			}
			fmt.Fprintf(&b, "%s (%s:%d)", f.Function, filepath.Base(f.File), f.Line)
		}
		if !more {
			return b.String()
		}
	}
}
