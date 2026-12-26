package balancer

import (
	"sync"
	"time"

	"github.com/wentbackward/hikyaku/internal/config"
)

// flowSlots is the number of parts a window is counted in: what happened leaves
// the statistics one part at a time.
const flowSlots = 30

// FlowStats tracks message flow statistics for a backend over a rolling window.
type FlowStats struct {
	mu    sync.Mutex
	slot  time.Duration // length of one part of the window
	slots [flowSlots]flowCounts
	open  int // requests sent and not completed, however old
}

// flowCounts is what completed in one part of the window.
type flowCounts struct {
	number                      int64 // which part since the epoch
	completed, success, timeout int
	sumTTFTMs                   float64
}

// NewFlowStats creates a new FlowStats tracker with the given window duration.
func NewFlowStats(windowSeconds int) *FlowStats {
	return &FlowStats{slot: config.Seconds(max(windowSeconds, 1)) / flowSlots}
}

// Dispatch records that a request was sent to this backend.
func (fs *FlowStats) Dispatch() {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.open++
}

// Withdraw takes back a Dispatch whose request says nothing about the backend.
func (fs *FlowStats) Withdraw() {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.open--
}

// Complete records that a request completed (regardless of outcome).
func (fs *FlowStats) Complete(success, timedOut bool, ttftMs float64) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.open--
	now := fs.now()
	c := &fs.slots[now%flowSlots]
	if c.number != now {
		*c = flowCounts{number: now}
	}
	c.completed++
	if timedOut {
		c.timeout++
	} else if success {
		c.success++
	}
	c.sumTTFTMs += ttftMs
}

// now is the number of the current part of the window.
func (fs *FlowStats) now() int64 { return time.Now().UnixNano() / int64(fs.slot) }

// GetStats returns the statistics of the requests that completed in the window.
func (fs *FlowStats) GetStats() (stats FlowSnapshot) {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	oldest := fs.now() - flowSlots + 1
	var sumTTFTMs float64
	for i := range fs.slots {
		if c := &fs.slots[i]; c.number >= oldest {
			stats.Completed += c.completed
			stats.Success += c.success
			stats.Timeout += c.timeout
			sumTTFTMs += c.sumTTFTMs
		}
	}
	stats.Stalled = max(fs.open, 0)
	stats.SuccessRate = 1
	if stats.Completed > 0 {
		stats.SuccessRate = float64(stats.Success) / float64(stats.Completed)
		stats.AvgTTFTMs = sumTTFTMs / float64(stats.Completed)
	}
	// Of all requests sent: many open ones make a timeout weigh less.
	if sent := stats.Completed + fs.open; sent > 0 {
		stats.TimeoutRate = float64(stats.Timeout) / float64(sent)
	}
	return stats
}

// FlowSnapshot is an immutable snapshot of flow statistics.
type FlowSnapshot struct {
	Completed   int
	Success     int
	Timeout     int
	Stalled     int // sent and not completed, however old
	SuccessRate float64
	TimeoutRate float64
	AvgTTFTMs   float64
}
