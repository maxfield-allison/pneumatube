package main

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The load tests drive a real `serve` (see loadRig) with many MCP client sessions at once. This
// file holds the short ones that run in `make test`; soak_linux_test.go holds the long run.

const (
	// shortSessions and shortRequests size the deterministic run: 8 sessions of 10 requests.
	shortSessions = 8
	shortRequests = 10
	// goroutineSlack is how many more goroutines than before the run may be left after shutdown:
	// the runtime and the HTTP stack start a few helpers lazily and keep them.
	goroutineSlack = 5
	// descriptorSlack is the same allowance for open file descriptors.
	descriptorSlack = 3
	// settleTime is how long a count gets to come back down after the server has stopped.
	settleTime = 10 * time.Second
)

// loadWallTime is the wall time of the load runs. A script that outlives it costs that long, which
// argues for a short one; but it also bounds the scripts that must succeed, and the machine these
// tests share has stalled every process for 3 seconds at once, so it is not shorter than this.
const loadWallTime = 5 * time.Second

// shortSettings are the limits of the short runs: a result over 1 KiB is cut.
var shortSettings = loadSettings{wallTime: loadWallTime, callTimeout: 10 * time.Second, maxResultBytes: 1024, slots: shortSessions, idleConns: shortSessions}

// shortOrder is the ten requests each session sends, one of every scenario and the simplest one
// twice. Session k starts at request k of the order, so that the sessions do not all run the
// same scenario at the same moment.
var shortOrder = []string{
	"search", "describe", "one call", "many calls", "parallel fan-out", "mixed tools",
	"script throws", "exceeds wall_time", "exceeds max_result_bytes", "one call",
}

func shortPlan(session int) requestPlan {
	return func(i int) (scenario, int, bool) {
		if i >= shortRequests {
			return scenario{}, 0, false
		}
		name := shortOrder[(i+session)%len(shortOrder)]
		return scenarios[scenarioIndex(name)], 1 + (session*3+i)%maxCallsInMix, true
	}
}

func TestLoadEightSessionsGetTheirOwnWellFormedRepliesAndLeaveNothingBehind(t *testing.T) {
	before := takeCensus()
	rig := startLoadRig(t, shortSettings)
	stats := newLoadStats()

	rig.drive(driveOptions{sessions: shortSessions, plan: shortPlan}, stats)
	code := rig.shutdown()

	if code != 0 {
		t.Errorf("serve exit code = %d, want 0", code)
	}
	if stats.problemCount() != 0 {
		t.Fatal(stats.describeProblems())
	}
	want := map[string]int{classOK: 56, classScriptErr: 8, classTimeout: 8, classTruncated: 8}
	for class, count := range want {
		if got := stats.classTotal(class); got != count {
			t.Errorf("%d requests ended %q, want %d", got, class, count)
		}
	}
	if got := stats.requestCount(); got != shortSessions*shortRequests {
		t.Errorf("%d requests were answered, want %d", got, shortSessions*shortRequests)
	}
	if notable := rig.meter.samples(); len(notable) != 0 {
		t.Errorf("the server logged above INFO: %v", notable)
	}
	after := waitForCensus(before, goroutineSlack, descriptorSlack)
	if after.goroutines > before.goroutines+goroutineSlack {
		t.Errorf("%d goroutines remain, %d before the run (allowing %d more)\n%s", after.goroutines, before.goroutines, goroutineSlack, goroutineDump())
	}
	if after.descriptors > before.descriptors+descriptorSlack {
		t.Errorf("%d file descriptors remain open, %d before the run (allowing %d more)", after.descriptors, before.descriptors, descriptorSlack)
	}
	if after.children != 0 {
		t.Errorf("%d child processes remain after shutdown, want 0", after.children)
	}
}

// census is a count of what the test process holds.
type census struct {
	goroutines, descriptors, children int
}

func takeCensus() census {
	runtime.GC()
	return census{goroutines: runtime.NumGoroutine(), descriptors: openDescriptors(), children: len(descendants())}
}

// waitForCensus polls until the counts are back within slack of before, or settleTime has passed,
// and returns the last reading. Goroutines and descriptors end shortly after the thing that held
// them, not at the same instant.
func waitForCensus(before census, goroutineSlack, descriptorSlack int) census {
	deadline := time.Now().Add(settleTime)
	for {
		now := takeCensus()
		settled := now.goroutines <= before.goroutines+goroutineSlack && now.descriptors <= before.descriptors+descriptorSlack && now.children == 0
		if settled || time.Now().After(deadline) {
			return now
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// goroutineDump returns the stacks of every goroutine, to say what a leak is made of.
func goroutineDump() string {
	buf := make([]byte, 1<<20)
	return string(buf[:runtime.Stack(buf, true)])
}

// slowScenario is a script that holds its slot for two seconds in one upstream call.
var slowScenario = scenario{
	name: "holds a slot", class: classOK,
	build: func(marker string, _ int) (string, map[string]any) {
		return toolExecute, map[string]any{"code": "await slow_tool({ms: 2000});\nreturn " + `"` + marker + `";`}
	},
	check: func(v replyView, marker string, _ int) string {
		return checkExecuted(v, marker, 1)
	},
}

func TestLoadAnswersBusyAtOnceWhenQueueingIsOffAndMoreScriptsArriveThanSlotsAndStartsNoExtraRunners(t *testing.T) {
	const slots, sessions = 2, 6
	settings := loadSettings{wallTime: 5 * time.Second, callTimeout: 5 * time.Second, maxResultBytes: 1024, slots: slots, idleConns: sessions, queueWait: "0s"}
	rig := startLoadRig(t, settings)
	stats := newLoadStats()
	peak := watchChildren()

	rig.drive(driveOptions{sessions: sessions, allowBusy: true, plan: func(int) requestPlan {
		return func(i int) (scenario, int, bool) { return slowScenario, 0, i == 0 }
	}}, stats)
	peakChildren := peak.stop()

	if stats.problemCount() != 0 {
		t.Fatal(stats.describeProblems())
	}
	if got := stats.classTotal(classOK); got != slots {
		t.Errorf("%d scripts ran, want %d, the number of slots", got, slots)
	}
	if got := stats.classTotal(classBusy); got != sessions-slots {
		t.Errorf("%d scripts were answered busy, want %d", got, sessions-slots)
	}
	if peakChildren > slots {
		t.Errorf("%d runner processes at the same moment, want at most %d", peakChildren, slots)
	}
	busy := stats.classLatency(classBusy)
	t.Logf("busy replies came after p50 %s, slowest %s; the scripts that ran took %s", percentile(busy, 50), percentile(busy, 100), percentile(stats.classLatency(classOK), 50))
	if slowest := percentile(busy, 100); slowest > time.Second {
		t.Errorf("a busy reply took %s, want it at once and not queued behind the 2s scripts", slowest)
	}
}

func TestLoadRunsEveryScriptWhenMoreArriveThanSlotsAndTheQueueHoldsThemAndStartsNoExtraRunners(t *testing.T) {
	const slots, sessions = 2, 6
	// Three scripts of 2s run on each slot, one after another, so the last waits about 4s.
	settings := loadSettings{wallTime: 5 * time.Second, callTimeout: 5 * time.Second, maxResultBytes: 1024, slots: slots, idleConns: sessions, queueWait: "30s"}
	rig := startLoadRig(t, settings)
	stats := newLoadStats()
	peak := watchChildren()

	rig.drive(driveOptions{sessions: sessions, plan: func(int) requestPlan {
		return func(i int) (scenario, int, bool) { return slowScenario, 0, i == 0 }
	}}, stats)
	peakChildren := peak.stop()

	if stats.problemCount() != 0 {
		t.Fatal(stats.describeProblems())
	}
	if got := stats.classTotal(classOK); got != sessions {
		t.Errorf("%d scripts ran, want all %d: the queue should hold those that found no slot", got, sessions)
	}
	if peakChildren > slots {
		t.Errorf("%d runner processes at the same moment, want at most %d", peakChildren, slots)
	}
	if got := rig.meter.counts().outcomes["busy"]; got != 0 {
		t.Errorf("%d scripts were logged busy, want none", got)
	}
}

// childWatch samples the number of child processes until stopped.
type childWatch struct {
	done chan struct{}
	peak chan int
}

// watchChildren starts counting the test process's descendants every 25 ms.
func watchChildren() *childWatch {
	w := &childWatch{done: make(chan struct{}), peak: make(chan int, 1)}
	go func() {
		most := 0
		for {
			most = max(most, len(descendants()))
			select {
			case <-w.done:
				w.peak <- most
				return
			case <-time.After(25 * time.Millisecond):
			}
		}
	}()
	return w
}

// stop ends the watch and returns the most child processes seen at once.
func (w *childWatch) stop() int {
	close(w.done)
	return <-w.peak
}

func TestLoadCancelsAScriptAndEndsItsRunnerWhenTheClientDisconnectsMidExecute(t *testing.T) {
	tests := []struct {
		name       string
		disconnect func(rig *loadRig, cancelCall context.CancelFunc)
	}{
		{"the client gives up on the call", func(_ *loadRig, cancelCall context.CancelFunc) { cancelCall() }},
		{"the connection is cut", func(rig *loadRig, _ context.CancelFunc) { rig.conns.cutAll() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := loadSettings{wallTime: 20 * time.Second, callTimeout: 20 * time.Second, maxResultBytes: 1024, slots: 2, idleConns: 2}
			rig := startLoadRig(t, settings)
			sess, err := rig.connect()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sess.Close() }() // best effort at the end of the test
			callCtx, cancelCall := context.WithCancel(context.Background())
			defer cancelCall()
			returned := make(chan error, 1)
			go func() {
				_, err := sess.CallTool(callCtx, &mcp.CallToolParams{Name: toolExecute, Arguments: map[string]any{"code": "await slow_tool({ms: 60000});\nreturn 1;"}})
				returned <- err
			}()
			eventually(t, 10*time.Second, "the script's runner and its upstream call to be running", func() bool {
				return len(descendants()) == 1 && rig.fake.ActiveToolCalls() == 1
			})

			tt.disconnect(rig, cancelCall)

			eventually(t, 5*time.Second, "the runner process to end", func() bool { return len(descendants()) == 0 })
			eventually(t, 5*time.Second, "the upstream call to be canceled", func() bool { return rig.fake.ActiveToolCalls() == 0 })
			eventually(t, 5*time.Second, "the script to be logged as canceled", func() bool { return rig.meter.counts().outcomes["canceled"] == 1 })
			select {
			case <-returned:
			case <-time.After(5 * time.Second):
				t.Error("the client's call did not return")
			}
		})
	}
}

// eventually polls until check is true, and fails the test when it is not within limit.
func eventually(t *testing.T, limit time.Duration, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("within %s, expected %s", limit, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
