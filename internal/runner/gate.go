package runner

import "sync"

// CallGate lets a limited number of calls run at once and starts the rest in the order they
// asked. It sits in front of the call timeout, so that the time a call waits for its turn is not
// time the upstream took to answer.
//
// The gate belongs to one run. A call that stops waiting because the run ended never leaves, which
// does not matter: nothing uses the gate after that.
type CallGate struct {
	mu      sync.Mutex
	free    int
	waiting []chan struct{}
}

// NewCallGate returns a gate that lets limit calls run at once.
func NewCallGate(limit int) *CallGate {
	return &CallGate{free: limit}
}

// Enter asks for a slot and returns a channel that is closed once the caller holds it, which is
// at once when a slot is free. Slots go to callers in the order Enter was called, so the caller
// must call it in the order the calls began. Every caller that held a slot must call Leave.
func (g *CallGate) Enter() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	turn := make(chan struct{})
	if g.free > 0 {
		g.free--
		close(turn)
		return turn
	}
	g.waiting = append(g.waiting, turn)
	return turn
}

// Leave gives a slot back, or passes it to the call that has waited longest.
func (g *CallGate) Leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.waiting) == 0 {
		g.free++
		return
	}
	next := g.waiting[0]
	g.waiting = g.waiting[1:]
	close(next)
}
