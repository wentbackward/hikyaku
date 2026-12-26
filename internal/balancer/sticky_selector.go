package balancer

import (
	"slices"
	"time"
)

// StickyLeastLoaded pins requests to a backend by affinity key,
// falling back to least-loaded when the pinned target is overloaded or unavailable.
type StickyLeastLoaded struct {
	store          AffinityStore
	maxConcurrency int
	kvCachePct     float64
	staleThreshold time.Duration
}

func NewStickyLeastLoaded(store AffinityStore, maxConcurrency int, kvCachePct float64, staleThreshold time.Duration) *StickyLeastLoaded {
	return &StickyLeastLoaded{
		store:          store,
		maxConcurrency: maxConcurrency,
		kvCachePct:     kvCachePct,
		staleThreshold: staleThreshold,
	}
}

func (s *StickyLeastLoaded) Select(pool []*BackendState, key string, ctx *RequestContext) (*BackendState, error) {
	if len(pool) == 0 {
		return nil, ErrNoHealthyBackend
	}

	staleThreshold := s.staleThreshold
	if ctx != nil && ctx.StaleThreshold > 0 {
		staleThreshold = ctx.StaleThreshold
	}

	// Try affinity pin
	if key != "" {
		if entry, ok := s.store.Get(key); ok {
			pinned := findByID(pool, entry.BackendID)
			if pinned != nil && !pinned.IsFailing() {
				overloaded := isOverloaded(pinned, s.maxConcurrency, s.kvCachePct, staleThreshold)
				if !overloaded {
					s.store.Touch(key)
					return pinned, nil
				}
				logAffinity("[lb] affinity key=%s pinned=%s OVERLOADED (inflight=%d, max=%d)",
					affinityLogKey(key), pinned.ID, pinned.InFlight.Load(), s.maxConcurrency)
			}
			if pinned == nil {
				logAffinity("[lb] affinity key=%s pinned=%s NOT IN POOL (pool=%v)",
					affinityLogKey(key), entry.BackendID, poolIDs(pool))
			} else {
				logAffinity("[lb] affinity key=%s pinned=%s FAILING (cooldown active)",
					affinityLogKey(key), pinned.ID)
			}
		} else {
			logAffinity("[lb] affinity key=%s MISS (no pin yet)", affinityLogKey(key))
		}
	}

	// Filter out ramping-up and failing backends for NEW affinity pins
	// (they can still be selected if no other option exists)
	filtered := make([]*BackendState, 0, len(pool))
	ramping := make([]*BackendState, 0, len(pool))
	failing := make([]*BackendState, 0, len(pool))
	for _, b := range pool {
		if b.IsFailing() {
			failing = append(failing, b)
		} else if b.IsRampingUp() {
			ramping = append(ramping, b)
		} else {
			filtered = append(filtered, b)
		}
	}

	// Prefer non-ramping, non-failing backends for new pins
	var chosen *BackendState
	var keyHash uint64
	if key != "" {
		keyHash = fnv64a([]byte(key))
	}
	if len(filtered) > 0 {
		chosen = pickLeastLoaded(filtered, staleThreshold, keyHash)
	} else if len(ramping) > 0 {
		// All non-failing backends are ramping — pick the least loaded among them
		chosen = pickLeastLoaded(ramping, staleThreshold, keyHash)
	} else if len(failing) > 0 {
		// Everything is failing — last resort, pick least loaded
		chosen = pickLeastLoaded(failing, staleThreshold, keyHash)
	} else {
		chosen = pickLeastLoaded(pool, staleThreshold, keyHash)
	}

	// Pin the new choice, but not to a failing backend. One that ramps up was
	// chosen only because there is no other.
	if key != "" && chosen != nil && !chosen.IsFailing() {
		s.store.Set(key, AffinityEntry{BackendID: chosen.ID})
	}

	return chosen, nil
}

// findByID returns the backend with the given ID from the pool, or nil.
func findByID(pool []*BackendState, id string) *BackendState {
	for _, b := range pool {
		if b.ID == id {
			return b
		}
	}
	return nil
}

// poolIDs extracts sorted backend IDs from a pool for logging.
func poolIDs(pool []*BackendState) []string {
	ids := make([]string, len(pool))
	for i, b := range pool {
		ids[i] = b.ID
	}
	slices.Sort(ids)
	return ids
}
