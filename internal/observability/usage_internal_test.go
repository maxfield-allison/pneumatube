package observability

import (
	"testing"
	"time"
)

// TestACallToAFoldedNameNeedsOnlyTheReadLock holds the read lock the way a scrape does and counts
// calls to names that are over the limit or invalid. They must find the "other" series without the
// write lock, which the held read lock would block for good.
func TestACallToAFoldedNameNeedsOnlyTheReadLock(t *testing.T) {
	f := newFunctionCounts(1, true)
	f.add("first", 0)
	f.add("second", 0) // over the limit: creates the "other" series
	f.add("Not A Name", 0)

	done := make(chan struct{})
	f.mu.RLock()
	go func() {
		defer close(done)
		f.add("third", 0)
		f.add("Not A Name", 0)
		f.add("first", 0)
	}()
	var finished bool
	select {
	case <-done:
		finished = true
	case <-time.After(2 * time.Second):
	}
	f.mu.RUnlock()

	if !finished {
		t.Fatal("counting a call to a folded name waited for the write lock")
	}
	<-done
	if got := f.series[functionKey{name: fallbackLabel}].Load(); got != 4 {
		t.Errorf("other = %d, want 4 calls (second, Not A Name, third, Not A Name)", got)
	}
}
