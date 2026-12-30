package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// The soak test is the long run: many sessions send a random mix of requests for minutes while
// the test watches the process's goroutines, descriptors, heap and children. It is off unless
// PNEUMATUBE_SOAK=1, and `make soak` sets that and the two numbers below.
const (
	soakEnv         = "PNEUMATUBE_SOAK"
	soakDurationEnv = "PNEUMATUBE_SOAK_DURATION"
	soakSessionsEnv = "PNEUMATUBE_SOAK_SESSIONS"
	// soakSlotsEnv sets limits.max_concurrent_scripts. It defaults to the number of sessions, so
	// that no script is turned away and the runners really are as many as the sessions.
	soakSlotsEnv = "PNEUMATUBE_SOAK_SLOTS"

	defaultSoakDuration = 2 * time.Minute
	defaultSoakSessions = 16
	// maxSoakSessions is the most client sessions a soak run may open, to be fair to the machine
	// it shares.
	maxSoakSessions = 64
	// soakReconnectEvery makes a session close its connection and open another after that many
	// requests, so that connection set-up and tear-down run all the time.
	soakReconnectEvery = 25
	// abortAfterProblems ends a run early once this many requests have ended wrong.
	abortAfterProblems = 20
	// maxRampUp is how long at most the sessions take to join; a tenth of the run is used for a
	// shorter run. Samples taken during it are not compared for growth.
	maxRampUp = 10 * time.Second
	// minGrowthSamples is how few samples still make first and last quarters worth comparing.
	minGrowthSamples = 8
	// spawnProbes is how many serial runs measure the cost of starting a runner.
	spawnProbes = 20
)

// soakMix is the share of each scenario in the random mix, in percent, in the order of scenarios.
var soakMix = map[string]int{
	"search": 10, "describe": 10, "one call": 20, "many calls": 20, "parallel fan-out": 15,
	"mixed tools": 10, "script throws": 9, "exceeds wall_time": 1, "exceeds max_result_bytes": 5,
}

// growthTolerance is how much a count may grow between the first and the last quarter of a run,
// compared by their medians, before the run fails: the larger of floor and relative of the first
// quarter's median.
type growthTolerance struct {
	floor    float64
	relative float64
}

var (
	goroutineTolerance  = growthTolerance{floor: 20, relative: 0.25}
	descriptorTolerance = growthTolerance{floor: 20, relative: 0.25}
	heapTolerance       = growthTolerance{floor: 16, relative: 0.25} // MiB, live heap after a collection
)

func (g growthTolerance) allowed(first float64) float64 { return max(g.floor, g.relative*first) }

func TestSoakServeUnderConcurrentSessions(t *testing.T) {
	if os.Getenv(soakEnv) != "1" {
		t.Skipf("soak run is off; set %s=1 (make soak does)", soakEnv)
	}
	duration := envDuration(t, soakDurationEnv, defaultSoakDuration)
	sessions := envInt(t, soakSessionsEnv, defaultSoakSessions)
	slots := envInt(t, soakSlotsEnv, sessions)
	if sessions < 1 || sessions > maxSoakSessions {
		t.Fatalf("%s=%d: a soak run takes 1 to %d sessions", soakSessionsEnv, sessions, maxSoakSessions)
	}
	denotest.Require(t)
	var report strings.Builder
	fmt.Fprintf(&report, "soak: %d sessions, %s, max_concurrent_scripts %d, %d CPUs, GOMAXPROCS %d\n", sessions, duration, slots, runtime.NumCPU(), runtime.GOMAXPROCS(0))
	reportSpawnCost(t, &report)

	before := takeCensus()
	settings := loadSettings{wallTime: loadWallTime, callTimeout: 10 * time.Second, maxResultBytes: 1024, slots: slots, idleConns: sessions + 4}
	rig := startLoadRig(t, settings)
	reportIdleRunner(t, rig, &report)

	stats := newLoadStats()
	var aborted atomic.Bool
	deadline := time.Now().Add(duration)
	logBefore := rig.meter.counts()
	cpuBefore := childrenCPUSeconds()
	rampUp := min(maxRampUp, duration/10)
	sampler := startSoakSampler(duration, stats)
	rig.drive(driveOptions{
		sessions: sessions, reconnectEvery: soakReconnectEvery, rampUp: rampUp, allowBusy: slots < sessions,
		plan: func(session int) requestPlan { return soakPlan(session, deadline, &aborted, stats) },
	}, stats)
	samples, peakChildren, meanChildren, peakChildRSS := sampler.stop()
	cpuAfter := childrenCPUSeconds()
	logAfter := rig.meter.counts()
	code := rig.shutdown()
	after := waitForCensus(before, goroutineSlack, descriptorSlack)

	fmt.Fprintf(&report, "\nrequests: %d in %s (%.1f/s)\n", stats.requestCount(), duration, float64(stats.requestCount())/duration.Seconds())
	writeOutcomes(&report, stats)
	writeLatencies(&report, stats)
	executes := stats.requestCount() - stats.scenarioTotal("search") - stats.scenarioTotal("describe")
	fmt.Fprintf(&report, "\nlog volume: %.0f bytes and %.2f lines per request (%.0f bytes per execute; search and describe log nothing); levels %v\n",
		float64(logAfter.bytes-logBefore.bytes)/float64(stats.requestCount()), float64(logAfter.lines-logBefore.lines)/float64(stats.requestCount()),
		float64(logAfter.bytes-logBefore.bytes)/float64(max(executes, 1)), logAfter.levels)
	fmt.Fprintf(&report, "script outcomes in the log: %v\n", logAfter.outcomes)
	fmt.Fprintf(&report, "runner processes at once: peak %d, mean %.1f, peak resident size of one %.0f MiB; processor time per execute %.0f ms (user+system, children)\n",
		peakChildren, meanChildren, peakChildRSS, (cpuAfter-cpuBefore)/float64(max(executes, 1))*1000)
	fmt.Fprintf(&report, "upstream tool calls at once: peak %d\n", rig.fake.PeakToolCalls())
	failures := writeSamplesAndGrowth(&report, samples, rampUp)
	fmt.Fprintf(&report, "\nafter shutdown (before the run): goroutines %d (%d), descriptors %d (%d), child processes %d (0), exit code %d\n",
		after.goroutines, before.goroutines, after.descriptors, before.descriptors, after.children, code)
	t.Log("\n" + report.String())

	if stats.problemCount() != 0 {
		t.Error(stats.describeProblems())
	}
	if notable := rig.meter.samples(); len(notable) != 0 {
		t.Errorf("the server logged above INFO %d times; first lines: %v", logAfter.levels["WARN"]+logAfter.levels["ERROR"]+logAfter.levels["UNPARSED"], notable)
	}
	for _, failure := range failures {
		t.Error(failure)
	}
	if code != 0 {
		t.Errorf("serve exit code = %d, want 0", code)
	}
	if after.goroutines > before.goroutines+goroutineSlack || after.descriptors > before.descriptors+descriptorSlack || after.children != 0 {
		t.Errorf("after shutdown: %+v, before the run: %+v; want counts back within %d goroutines and %d descriptors, and no children", after, before, goroutineSlack, descriptorSlack)
	}
}

// soakPlan is the random mix of one session. Each session has its own generator with a fixed
// seed, so two runs of the same shape send the same requests, though how they interleave differs.
func soakPlan(session int, deadline time.Time, aborted *atomic.Bool, stats *loadStats) requestPlan {
	rng := rand.New(rand.NewPCG(uint64(session)+1, 1)) //nolint:gosec // a repeatable request mix, not a secret
	var weighted []string
	for name, share := range soakMix {
		for range share {
			weighted = append(weighted, name)
		}
	}
	slices.Sort(weighted) // map order is random; the mix must not be
	return func(int) (scenario, int, bool) {
		if time.Now().After(deadline) || aborted.Load() {
			return scenario{}, 0, false
		}
		if stats.problemCount() >= abortAfterProblems {
			aborted.Store(true)
			return scenario{}, 0, false
		}
		name := weighted[rng.IntN(len(weighted))]
		return scenarios[scenarioIndex(name)], 1 + rng.IntN(maxCallsInMix), true
	}
}

// soakSample is one reading of what the test process holds.
type soakSample struct {
	at                      time.Duration
	requests                int
	goroutines, descriptors int
	heapMiB, rssMiB         float64
	children                int
	childrenMiB             float64
}

// soakSampler reads the process's counts at intervals, and the number of child processes much
// more often, because runners live for a fraction of a second.
type soakSampler struct {
	stats *loadStats
	began time.Time
	// until is when the load stops asking for new requests. A reading after it sees sessions
	// finishing and closing, which is not the steady state the growth check compares.
	until time.Time
	done  chan struct{}
	wg    sync.WaitGroup

	mu           sync.Mutex
	samples      []soakSample
	peakChildren int
	childSum     int
	childReads   int
	peakChildMiB float64
}

const childReadEvery = 250 * time.Millisecond

func startSoakSampler(duration time.Duration, stats *loadStats) *soakSampler {
	interval := min(10*time.Second, max(time.Second, duration/24))
	s := &soakSampler{stats: stats, began: time.Now(), until: time.Now().Add(duration), done: make(chan struct{})}
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		s.readEvery(interval, s.takeSample)
	}()
	go func() {
		defer s.wg.Done()
		s.readEvery(childReadEvery, s.takeChildren)
	}()
	return s
}

func (s *soakSampler) readEvery(interval time.Duration, read func()) {
	for {
		select {
		case <-s.done:
			return
		case <-time.After(interval):
			read()
		}
	}
}

func (s *soakSampler) takeSample() {
	if time.Now().After(s.until) {
		return
	}
	runtime.GC() // so that the heap figure is what is held, not what is waiting to be collected
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	kids := descendants()
	var kidBytes int64
	for _, k := range kids {
		kidBytes += k.rssBytes
	}
	sample := soakSample{
		at: time.Since(s.began).Round(time.Second), requests: s.stats.requestCount(),
		goroutines: runtime.NumGoroutine(), descriptors: openDescriptors(),
		heapMiB: float64(mem.HeapAlloc) / (1 << 20), rssMiB: float64(residentBytes("self")) / (1 << 20),
		children: len(kids), childrenMiB: float64(kidBytes) / (1 << 20),
	}
	s.mu.Lock()
	s.samples = append(s.samples, sample)
	s.mu.Unlock()
}

func (s *soakSampler) takeChildren() {
	kids := descendants()
	var peakOne int64
	for _, k := range kids {
		peakOne = max(peakOne, k.rssBytes)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.peakChildren = max(s.peakChildren, len(kids))
	s.childSum += len(kids)
	s.childReads++
	s.peakChildMiB = max(s.peakChildMiB, float64(peakOne)/(1<<20))
}

// stop ends the sampling and returns the samples, the most child processes seen at once, their
// mean number and the largest resident size of any one of them in MiB.
func (s *soakSampler) stop() (samples []soakSample, peak int, mean, peakMiB float64) {
	close(s.done)
	s.wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.samples, s.peakChildren, float64(s.childSum) / float64(max(s.childReads, 1)), s.peakChildMiB
}

// writeSamplesAndGrowth prints the samples and judges growth between the first and last quarter.
// It returns one message for each count that grew past its tolerance.
func writeSamplesAndGrowth(w *strings.Builder, samples []soakSample, rampUp time.Duration) []string {
	fmt.Fprintf(w, "\nsamples (heap is live bytes after a collection; rss is this process, kids the runner processes):\n")
	tw := tabwriter.NewWriter(w, 2, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "at\trequests\tgoroutines\tfds\theap MiB\trss MiB\tkids\tkids MiB\t")
	for _, s := range samples {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%.1f\t%.0f\t%d\t%.0f\t\n", s.at, s.requests, s.goroutines, s.descriptors, s.heapMiB, s.rssMiB, s.children, s.childrenMiB)
	}
	_ = tw.Flush() // a strings.Builder does not fail
	samples = slices.DeleteFunc(slices.Clone(samples), func(s soakSample) bool { return s.at < rampUp })
	if len(samples) < minGrowthSamples {
		fmt.Fprintf(w, "growth: %d samples after the %s ramp-up, fewer than %d, too few to compare quarters\n", len(samples), rampUp, minGrowthSamples)
		return nil
	}
	checks := []struct {
		name      string
		tolerance growthTolerance
		value     func(soakSample) float64
	}{
		{"goroutines", goroutineTolerance, func(s soakSample) float64 { return float64(s.goroutines) }},
		{"descriptors", descriptorTolerance, func(s soakSample) float64 { return float64(s.descriptors) }},
		{"heap MiB", heapTolerance, func(s soakSample) float64 { return s.heapMiB }},
	}
	var failures []string
	fmt.Fprintf(w, "growth after the %s ramp-up, median of the last quarter against the first:\n", rampUp)
	for _, c := range checks {
		values := make([]float64, len(samples))
		for i, s := range samples {
			values[i] = c.value(s)
		}
		quarter := len(values) / 4
		first, last := median(values[:quarter]), median(values[len(values)-quarter:])
		allowed := c.tolerance.allowed(first)
		verdict := "ok"
		if last-first > allowed {
			verdict = "GREW"
			failures = append(failures, fmt.Sprintf("%s grew from a median of %.1f in the first quarter to %.1f in the last, more than the %.1f allowed", c.name, first, last, allowed))
		}
		fmt.Fprintf(w, "  %-11s first %.1f  last %.1f  change %+.1f  allowed +%.1f  %s\n", c.name, first, last, last-first, allowed, verdict)
	}
	return failures
}

func median(values []float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

// scenarioTotal returns how many requests of a scenario have been judged.
func (s *loadStats) scenarioTotal(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, n := range s.classes[name] {
		total += n
	}
	return total
}

// writeOutcomes prints how each scenario's requests ended.
func writeOutcomes(w *strings.Builder, stats *loadStats) {
	stats.mu.Lock()
	defer stats.mu.Unlock()
	fmt.Fprintf(w, "\noutcomes by scenario:\n")
	tw := tabwriter.NewWriter(w, 2, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "scenario\trequests\tended as\t")
	for _, sc := range scenarios {
		byClass := stats.classes[sc.name]
		var parts []string
		total := 0
		for class, n := range byClass {
			parts = append(parts, fmt.Sprintf("%s %d", class, n))
			total += n
		}
		slices.Sort(parts)
		fmt.Fprintf(tw, "%s\t%d\t%s\t\n", sc.name, total, strings.Join(parts, ", "))
	}
	_ = tw.Flush() // a strings.Builder does not fail
}

// writeLatencies prints the latency of each scenario, and of every execute together.
func writeLatencies(w *strings.Builder, stats *loadStats) {
	fmt.Fprintf(w, "\nlatency as the client saw it, from sending to the whole reply:\n")
	tw := tabwriter.NewWriter(w, 2, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "scenario\tn\tp50\tp95\tp99\tmax\t")
	var executeNames []string
	for _, sc := range scenarios {
		if sc.name != "search" && sc.name != "describe" {
			executeNames = append(executeNames, sc.name)
		}
		writeLatencyRow(tw, sc.name, stats.latencySummary(sc.name))
	}
	writeLatencyRow(tw, "all execute", stats.latencySummary(executeNames...))
	var scripted []string // executes whose script ran to the end: no wall-time wait
	for _, name := range executeNames {
		if name != "exceeds wall_time" {
			scripted = append(scripted, name)
		}
	}
	writeLatencyRow(tw, "execute but wall_time", stats.latencySummary(scripted...))
	_ = tw.Flush() // a strings.Builder does not fail
}

func writeLatencyRow(tw *tabwriter.Writer, name string, sorted []time.Duration) {
	fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\t\n", name, len(sorted),
		percentile(sorted, 50).Round(time.Millisecond), percentile(sorted, 95).Round(time.Millisecond),
		percentile(sorted, 99).Round(time.Millisecond), percentile(sorted, 100).Round(time.Millisecond))
}

// reportSpawnCost runs a trivial script serially on a supervisor of its own and reports what
// starting a fresh runner process costs: the time from starting the process to its ready signal,
// the script's own run time, and the processor time the children used.
func reportSpawnCost(t *testing.T, w *strings.Builder) {
	t.Helper()
	sup, err := runner.New(runner.Config{Engines: []runner.Engine{runner.EngineDeno}, DenoPath: denotest.Require(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sup.Close() }() // best effort at the end of the measurement
	var startup, total []time.Duration
	cpuBefore := childrenCPUSeconds()
	for range spawnProbes {
		began := time.Now()
		res, err := sup.Execute(t.Context(), runner.Request{Language: runner.TypeScript, Code: "return 1;"})
		if err != nil || !res.OK {
			t.Fatalf("spawn probe: %v %+v", err, res.Error)
		}
		total = append(total, time.Since(began))
		startup = append(startup, time.Duration(res.StartupMS*float64(time.Millisecond)))
	}
	cpu := childrenCPUSeconds() - cpuBefore
	slices.Sort(startup)
	slices.Sort(total)
	fmt.Fprintf(w, "runner start, %d serial runs of `return 1`, one fresh Deno process each: ready after p50 %s p95 %s; whole Execute p50 %s p95 %s; processor time %.0f ms per run\n",
		spawnProbes, percentile(startup, 50).Round(time.Millisecond), percentile(startup, 95).Round(time.Millisecond),
		percentile(total, 50).Round(time.Millisecond), percentile(total, 95).Round(time.Millisecond), cpu/spawnProbes*1000)
}

// idleProbe holds a runner for 600 ms in one upstream call, inside the soak run's wall time.
var idleProbe = scenario{
	name: "idle probe", class: classOK,
	build: func(marker string, _ int) (string, map[string]any) {
		return toolExecute, map[string]any{"code": "await slow_tool({ms: 600});\nreturn " + `"` + marker + `";`}
	},
	check: func(v replyView, marker string, _ int) string { return checkExecuted(v, marker, 1) },
}

// reportIdleRunner holds one script for a moment and reports the size of its runner process.
func reportIdleRunner(t *testing.T, rig *loadRig, w *strings.Builder) {
	t.Helper()
	sess, err := rig.connect()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }() // best effort
	finished := make(chan outcome, 1)
	go func() { finished <- callScenario(sess, idleProbe, "idle-probe", 0, false) }()
	var largest int64
	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		for _, k := range descendants() {
			largest = max(largest, k.rssBytes)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if out := <-finished; out.problem != "" {
		t.Fatal(out.problem)
	}
	fmt.Fprintf(w, "one runner holding a script on one upstream call: %.0f MiB resident\n", float64(largest)/(1<<20))
}

func envDuration(t *testing.T, name string, fallback time.Duration) time.Duration {
	t.Helper()
	text := os.Getenv(name)
	if text == "" {
		return fallback
	}
	d, err := time.ParseDuration(text)
	if err != nil || d <= 0 {
		t.Fatalf("%s=%q is not a positive duration such as 90s or 10m", name, text)
	}
	return d
}

func envInt(t *testing.T, name string, fallback int) int {
	t.Helper()
	text := os.Getenv(name)
	if text == "" {
		return fallback
	}
	n, err := strconv.Atoi(text)
	if err != nil || n <= 0 {
		t.Fatalf("%s=%q is not a positive whole number", name, text)
	}
	return n
}
