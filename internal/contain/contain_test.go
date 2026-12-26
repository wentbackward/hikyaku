package contain

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"testing"
)

type nilError struct{ msg string }

func (e *nilError) Error() string { return e.msg }

// The line names the fault and where it happened, and quotes no text the
// panic's value carries.
func TestDo_LogsTheFaultWithoutItsText(t *testing.T) {
	const secret = "PROMPT-TEXT"
	var m map[string]int
	var ne *nilError
	for name, tc := range map[string]struct {
		f    func()
		want string
	}{
		"runtime error":        {func() { m[secret] = 1 }, "assignment to entry in nil map"},
		"text":                 {func() { panic(secret) }, "<string len=11>"},
		"error":                {func() { panic(errors.New(secret)) }, "<error type="},
		"other value":          {func() { panic([]string{secret}) }, "<[]string>"},
		"error that panics":    {func() { panic(ne) }, "<*contain.nilError>"},
		"panic while deferred": {func() { defer func() { panic(secret) }(); panic("first") }, "<string len=11>"},
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&buf)
			defer log.SetOutput(prev)
			var counted []string
			if Do("work", func(where string) { counted = append(counted, where) }, tc.f) {
				t.Error("Do reported that f returned")
			}
			line := buf.String()
			if !strings.Contains(line, "recovered in work: "+tc.want) || !strings.Contains(line, "contain_test.go:") || strings.Contains(line, secret) {
				t.Errorf("logged %q", line)
			}
			if fmt.Sprint(counted) != "[work]" {
				t.Errorf("counted %v", counted)
			}
		})
	}
}

func TestDoInRequest_PassesAnAbortThrough(t *testing.T) {
	defer func() {
		if v := recover(); v != http.ErrAbortHandler { //nolint:errorlint // the very value net/http compares
			t.Errorf("recovered %v, want http.ErrAbortHandler", v)
		}
	}()
	DoInRequest("work", func(string) { t.Error("counted an abort") }, func() { panic(http.ErrAbortHandler) })
	t.Error("returned")
}
