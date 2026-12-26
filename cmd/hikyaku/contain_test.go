package main

import (
	"os"
	"syscall"
	"testing"
)

// A reload that panics does not end the process, nor later reloads.
func TestOnSignal_GoesOnAfterAPanic(t *testing.T) {
	ch := make(chan os.Signal, 2)
	ch <- syscall.SIGHUP
	ch <- syscall.SIGHUP
	close(ch)
	runs, counted := 0, 0
	onSignal(ch, "reload", func(string) { counted++ }, func() {
		runs++
		if runs == 1 {
			panic("first run")
		}
	})
	if runs != 2 || counted != 1 {
		t.Errorf("%d runs, %d panics counted; want 2 and 1", runs, counted)
	}
}
