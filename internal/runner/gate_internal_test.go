package runner

import "testing"

func granted(turn <-chan struct{}) bool {
	select {
	case <-turn:
		return true
	default:
		return false
	}
}

func TestCallGateAdmitsOnlyItsLimitAtOnce(t *testing.T) {
	t.Parallel()
	g := NewCallGate(2)

	first, second, third := g.Enter(), g.Enter(), g.Enter()

	if !granted(first) || !granted(second) || granted(third) {
		t.Fatalf("granted = %v %v %v, want the first two only", granted(first), granted(second), granted(third))
	}
}

func TestCallGateStartsWaitingCallsInTheOrderTheyAsked(t *testing.T) {
	t.Parallel()
	g := NewCallGate(1)
	running := g.Enter()
	waiting := []<-chan struct{}{g.Enter(), g.Enter(), g.Enter()}
	if !granted(running) {
		t.Fatal("the first call should hold the slot at once")
	}

	for i := range waiting {
		g.Leave()

		for j, turn := range waiting {
			if want := j <= i; granted(turn) != want {
				t.Fatalf("after %d leaves, waiting call %d granted = %v, want %v", i+1, j, granted(turn), want)
			}
		}
	}
}

func TestCallGateGivesAFreedSlotToTheNextCallThatArrives(t *testing.T) {
	t.Parallel()
	g := NewCallGate(1)
	first := g.Enter()
	g.Leave()

	second := g.Enter()

	if !granted(first) || !granted(second) {
		t.Fatalf("granted = %v %v, want the second call to run at once", granted(first), granted(second))
	}
}
