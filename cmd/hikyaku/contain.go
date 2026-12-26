package main

import (
	"errors"
	"log"
	"net/http"
	"os"

	"github.com/wentbackward/hikyaku/internal/contain"
)

// onSignal runs f for each signal on ch, until ch is closed. A panic in f ends
// that run only: the next signal runs f again.
func onSignal(ch <-chan os.Signal, where string, count contain.Count, f func()) {
	for range ch {
		contain.Do(where, count, f)
	}
}

// serve runs a listener's Serve call and ends the process when it stops for
// any reason but a shutdown, a panic in it included: a process that has lost
// a listener must be seen to be down, and be restarted.
func serve(name string, count contain.Count, run func() error) {
	var err error
	if !contain.Do("listener", count, func() { err = run() }) {
		log.Fatalf("%s: stopped by an internal error", name)
	}
	if !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("%s: %v", name, err)
	}
}
