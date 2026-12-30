package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/server"
)

// Outcome classes a request can end in. For execute, a class other than these is the error type
// the server reported.
const (
	classOK        = "ok"
	classTruncated = "truncated"
	classScriptErr = "Error"
	classTimeout   = "timeout"
	classBusy      = "busy"
	// classTransport is a reply that never came or was not well formed; no scenario expects it.
	classTransport = "transport_error"
	// classToolError is search or describe answering with an error.
	classToolError = "tool_error"
)

const (
	toolSearch   = "search"
	toolDescribe = "describe"
	toolExecute  = "execute"
	// callDeadline is how long a client waits for one reply before it counts as lost.
	callDeadline = time.Minute
	// parallelFanOut is the number of calls the parallel scenario starts together; the server lets
	// 8 of one script be with the upstream at once, so two of them wait their turn.
	parallelFanOut = 10
	maxCallsInMix  = 10
)

// replyView is a tool reply as a client sees it.
type replyView struct {
	text    string
	isError bool
	// exec is the decoded reply of an execute call, nil for the other tools.
	exec *server.ExecuteReply
}

// scenario is one kind of request, with the class it must end in and a check of its contents.
type scenario struct {
	name  string
	class string
	// build returns the tool and arguments of one request. marker is unique to the request and n
	// varies the request's size; a scenario that has no use for n ignores it.
	build func(marker string, n int) (tool string, args map[string]any)
	// check returns what is wrong with the reply, or "" when it is right.
	check func(v replyView, marker string, n int) string
}

// scenarios are the requests the load tests send. A script returns a value built from its
// marker, so a reply that reaches the wrong session cannot pass for the right one.
var scenarios = []scenario{
	{
		name: "search", class: classOK,
		build: func(marker string, n int) (string, map[string]any) {
			return toolSearch, map[string]any{"query": searchTerms[n%len(searchTerms)].query, "limit": 5}
		},
		check: func(v replyView, _ string, n int) string {
			return mustContain(v.text, searchTerms[n%len(searchTerms)].function)
		},
	},
	{
		name: "describe", class: classOK,
		build: func(marker string, n int) (string, map[string]any) {
			return toolDescribe, map[string]any{"names": []string{searchTerms[n%len(searchTerms)].function}}
		},
		check: func(v replyView, _ string, n int) string {
			own := searchTerms[n%len(searchTerms)].function
			if problem := mustContain(v.text, "declare function "+own+"("); problem != "" {
				return problem
			}
			for _, other := range searchTerms {
				if other.function != own && strings.Contains(v.text, "declare function "+other.function+"(") {
					return "describe(" + own + ") also described " + other.function
				}
			}
			return ""
		},
	},
	{
		name: "one call", class: classOK,
		build: func(marker string, _ int) (string, map[string]any) {
			return toolExecute, map[string]any{"code": fmt.Sprintf("return await echo({text: %q});", marker)}
		},
		check: func(v replyView, marker string, _ int) string {
			return checkExecuted(v, "echo: "+marker, 1)
		},
	},
	{
		name: "many calls", class: classOK,
		build: func(marker string, n int) (string, map[string]any) {
			code := fmt.Sprintf("const out = [];\nfor (let i = 0; i < %d; i++) { out.push(await echo({text: %q + \"-\" + i})); }\nreturn out;", n, marker)
			return toolExecute, map[string]any{"code": code}
		},
		check: func(v replyView, marker string, n int) string {
			want := make([]string, n)
			for i := range want {
				want[i] = fmt.Sprintf("echo: %s-%d", marker, i)
			}
			return checkExecuted(v, want, n)
		},
	},
	{
		name: "parallel fan-out", class: classOK,
		build: func(marker string, _ int) (string, map[string]any) {
			code := fmt.Sprintf("return await Promise.all(Array.from({length: %d}, (_, i) => echo({text: %q + \"-\" + i})));", parallelFanOut, marker)
			return toolExecute, map[string]any{"code": code}
		},
		check: func(v replyView, marker string, _ int) string {
			want := make([]string, parallelFanOut)
			for i := range want {
				want[i] = fmt.Sprintf("echo: %s-%d", marker, i)
			}
			return checkExecuted(v, want, parallelFanOut)
		},
	},
	{
		name: "mixed tools", class: classOK,
		build: func(marker string, _ int) (string, map[string]any) {
			code := fmt.Sprintf("const u = await get_user({id: 7});\nconst o = await list_items({status: \"open\"});\nconst e = await echo({text: %q});\nreturn {marker: %q, user: u.name, open: o.total, echo: e};", marker, marker)
			return toolExecute, map[string]any{"code": code}
		},
		check: func(v replyView, marker string, _ int) string {
			return checkExecuted(v, map[string]any{"marker": marker, "user": "Ann", "open": 2, "echo": "echo: " + marker}, 3)
		},
	},
	{
		name: "script throws", class: classScriptErr,
		build: func(marker string, _ int) (string, map[string]any) {
			return toolExecute, map[string]any{"code": fmt.Sprintf("await echo({text: %q});\nthrow new Error(%q);", marker, "boom "+marker)}
		},
		check: func(v replyView, marker string, _ int) string {
			if v.exec.Error == nil || v.exec.Error.Message != "boom "+marker || v.exec.Error.Line != 2 {
				return fmt.Sprintf("error = %+v, want message %q on line 2", v.exec.Error, "boom "+marker)
			}
			return checkCalls(v.exec, 1)
		},
	},
	{
		name: "exceeds wall_time", class: classTimeout,
		build: func(marker string, _ int) (string, map[string]any) {
			return toolExecute, map[string]any{"code": fmt.Sprintf("await echo({text: %q});\nfor (;;) {}", marker)}
		},
		check: func(v replyView, _ string, _ int) string {
			return checkCalls(v.exec, 1)
		},
	},
	{
		name: "exceeds max_result_bytes", class: classTruncated,
		build: func(marker string, _ int) (string, map[string]any) {
			return toolExecute, map[string]any{"code": fmt.Sprintf("return %q + \"-\" + \"x\".repeat(5000);", marker)}
		},
		check: func(v replyView, marker string, _ int) string {
			var got string
			if err := json.Unmarshal(v.exec.Result, &got); err != nil || !strings.HasPrefix(got, `"`+marker+"-x") || !v.exec.ResultTruncated {
				return fmt.Sprintf("result %q truncated=%v, want a cut result that starts with %q", truncateText(string(v.exec.Result), 60), v.exec.ResultTruncated, marker)
			}
			return ""
		},
	},
}

// searchTerms are the queries search and describe cycle through, with the function each finds.
var searchTerms = []struct{ query, function string }{
	{"echo plain text", "echo"},
	{"look up one user", "get_user"},
	{"list items by status", "list_items"},
}

// scenarioIndex finds a scenario by name.
func scenarioIndex(name string) int {
	return slices.IndexFunc(scenarios, func(s scenario) bool { return s.name == name })
}

func mustContain(text, want string) string {
	if !strings.Contains(text, want) {
		return fmt.Sprintf("reply %q does not contain %q", truncateText(text, 120), want)
	}
	return ""
}

// checkExecuted checks that a script returned want after making calls calls that all succeeded.
// want and the script's result are compared as JSON values.
func checkExecuted(v replyView, want any, calls int) string {
	var got any
	if err := json.Unmarshal(v.exec.Result, &got); err != nil {
		return fmt.Sprintf("result %q is not JSON: %v", truncateText(string(v.exec.Result), 60), err)
	}
	encoded, err := json.Marshal(want)
	if err != nil {
		return err.Error()
	}
	var expected any
	if err := json.Unmarshal(encoded, &expected); err != nil {
		return err.Error()
	}
	if !reflect.DeepEqual(got, expected) {
		return fmt.Sprintf("result %s, want %s", truncateText(string(v.exec.Result), 200), truncateText(string(encoded), 200))
	}
	return checkCalls(v.exec, calls)
}

// checkCalls checks that the reply lists the calls the script made, all of them successful unless
// the script's own failure is the point.
func checkCalls(reply *server.ExecuteReply, calls int) string {
	if len(reply.Calls) != calls {
		return fmt.Sprintf("%d calls listed, want %d", len(reply.Calls), calls)
	}
	for _, c := range reply.Calls {
		if c.Outcome != "ok" {
			return fmt.Sprintf("call %s ended %q", c.Name, c.Outcome)
		}
	}
	return ""
}

// outcome is what one request came to.
type outcome struct {
	scenario string
	class    string
	latency  time.Duration
	// problem is empty for a request that ended in the class its scenario expects, with the
	// contents it expects.
	problem string
}

// callScenario sends one request and judges the reply. The scenario's class is the only one that
// counts as right; allowBusy additionally accepts "busy", which a server over its script limit
// answers by design.
func callScenario(sess *mcp.ClientSession, sc scenario, marker string, n int, allowBusy bool) outcome {
	tool, args := sc.build(marker, n)
	ctx, cancel := context.WithTimeout(context.Background(), callDeadline)
	defer cancel()
	began := time.Now()
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	out := outcome{scenario: sc.name, latency: time.Since(began)}
	if err != nil {
		out.class, out.problem = classTransport, fmt.Sprintf("%s %s: %v", sc.name, marker, err)
		return out
	}
	view, problem := readReply(tool, res)
	if problem != "" {
		out.class, out.problem = classTransport, fmt.Sprintf("%s %s: %s", sc.name, marker, problem)
		return out
	}
	out.class = classify(tool, view)
	switch {
	case out.class == classBusy && allowBusy:
	case out.class != sc.class:
		out.problem = fmt.Sprintf("%s %s ended %q, want %q: %s%s", sc.name, marker, out.class, sc.class, truncateText(view.text, 160), describeCalls(view.exec))
	default:
		if wrong := sc.check(view, marker, n); wrong != "" {
			out.problem = fmt.Sprintf("%s %s: %s", sc.name, marker, wrong)
		}
	}
	return out
}

// describeCalls lists the calls an execute reply reports, with their durations, so that a script
// that ended in an unexpected class can be told apart: slow upstream calls or a slow script.
func describeCalls(reply *server.ExecuteReply) string {
	if reply == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("; calls:")
	for _, c := range reply.Calls {
		fmt.Fprintf(&b, " %s=%.0fms/%s", c.Name, c.DurationMS, c.Outcome)
	}
	return b.String()
}

// readReply checks that a reply is well formed: one text item, and for execute strictly the
// JSON object the server documents, agreeing with the tool-error flag.
func readReply(tool string, res *mcp.CallToolResult) (replyView, string) {
	if len(res.Content) != 1 {
		return replyView{}, fmt.Sprintf("%d content items, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		return replyView{}, fmt.Sprintf("content is %T, want text", res.Content[0])
	}
	view := replyView{text: tc.Text, isError: res.IsError}
	if tool != toolExecute {
		return view, ""
	}
	dec := json.NewDecoder(strings.NewReader(tc.Text))
	dec.DisallowUnknownFields()
	var reply server.ExecuteReply
	if err := dec.Decode(&reply); err != nil {
		return view, fmt.Sprintf("reply is not an execute reply: %v: %s", err, truncateText(tc.Text, 160))
	}
	switch {
	case reply.OK == res.IsError:
		return view, fmt.Sprintf("ok=%v but isError=%v", reply.OK, res.IsError)
	case !reply.OK && reply.Error == nil:
		return view, "ok=false with no error"
	case reply.Logs == nil || reply.Calls == nil:
		return view, "logs or calls missing"
	}
	view.exec = &reply
	return view, ""
}

// classify names the class a reply ended in.
func classify(tool string, v replyView) string {
	switch {
	case tool != toolExecute && v.isError:
		return classToolError
	case tool != toolExecute:
		return classOK
	case v.exec.OK && v.exec.ResultTruncated:
		return classTruncated
	case v.exec.OK:
		return classOK
	}
	return v.exec.Error.Type
}

// loadStats collects the outcomes of a run.
type loadStats struct {
	mu        sync.Mutex
	requests  int
	classes   map[string]map[string]int // scenario → class → count
	latencies map[string][]time.Duration
	// classLatencies are the same latencies by the class the request ended in.
	classLatencies map[string][]time.Duration
	problems       []string
	problemN       int
}

const maxProblemSamples = 20

func newLoadStats() *loadStats {
	return &loadStats{classes: map[string]map[string]int{}, latencies: map[string][]time.Duration{}, classLatencies: map[string][]time.Duration{}}
}

func (s *loadStats) record(o outcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	if s.classes[o.scenario] == nil {
		s.classes[o.scenario] = map[string]int{}
	}
	s.classes[o.scenario][o.class]++
	s.latencies[o.scenario] = append(s.latencies[o.scenario], o.latency)
	s.classLatencies[o.class] = append(s.classLatencies[o.class], o.latency)
	if o.problem != "" {
		s.problemN++
		if len(s.problems) < maxProblemSamples {
			s.problems = append(s.problems, o.problem)
		}
	}
}

// problemCount returns how many requests so far ended wrong.
func (s *loadStats) problemCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.problemN
}

// classTotal returns how many requests, over every scenario, ended in class.
func (s *loadStats) classTotal(class string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, byClass := range s.classes {
		total += byClass[class]
	}
	return total
}

// requestCount returns how many requests have been judged.
func (s *loadStats) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// requestPlan decides what one session sends: next returns the scenario and size of request i, or
// false when the session is done.
type requestPlan func(i int) (sc scenario, n int, more bool)

// sessionPlan makes the plan of one session of a run.
type sessionPlan func(session int) requestPlan

// driveOptions describe how a run drives its sessions.
type driveOptions struct {
	sessions int
	plan     sessionPlan
	// reconnectEvery closes a session's connection after that many requests and opens another; zero
	// keeps one connection for the whole run.
	reconnectEvery int
	// rampUp spreads the sessions' first requests over that long: session k of n starts k/n of it
	// after the first, as clients that join one by one do, instead of all in the same instant.
	rampUp time.Duration
	// allowBusy accepts "busy" replies, for a run that has more scripts than slots on purpose.
	allowBusy bool
}

// drive runs every session to the end of its plan, each on its own goroutine with its own MCP
// connection, and returns when the last one is done.
func (r *loadRig) drive(opts driveOptions, stats *loadStats) {
	var wg sync.WaitGroup
	for session := range opts.sessions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.runSession(session, opts, stats)
		}()
	}
	wg.Wait()
}

func (r *loadRig) runSession(session int, opts driveOptions, stats *loadStats) {
	next := opts.plan(session)
	time.Sleep(opts.rampUp * time.Duration(session) / time.Duration(opts.sessions))
	var sess *mcp.ClientSession
	defer func() {
		if sess != nil {
			_ = sess.Close() // best effort: the run is over
		}
	}()
	connection := 0
	for i := 0; ; i++ {
		sc, n, more := next(i)
		if !more {
			return
		}
		if sess == nil {
			var err error
			if sess, err = r.connect(); err != nil {
				stats.record(outcome{scenario: sc.name, class: classTransport, problem: fmt.Sprintf("session %d connecting: %v", session, err)})
				return
			}
			connection++
		}
		marker := fmt.Sprintf("s%02d-c%d-r%d", session, connection, i)
		stats.record(callScenario(sess, sc, marker, n, opts.allowBusy))
		if opts.reconnectEvery > 0 && (i+1)%opts.reconnectEvery == 0 {
			_ = sess.Close() // a client that goes away between requests
			sess = nil
		}
	}
}

// percentile returns the p-th percentile (0-100) of sorted, by nearest rank.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(float64(len(sorted))*p/100 + 0.999999)
	return sorted[min(max(rank, 1), len(sorted))-1]
}

// latencySummary returns the sorted latencies of the named scenarios, or of every scenario when
// none is named.
func (s *loadStats) latencySummary(names ...string) []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []time.Duration
	for name, took := range s.latencies {
		if len(names) == 0 || slices.Contains(names, name) {
			all = append(all, took...)
		}
	}
	slices.Sort(all)
	return all
}

// classLatency returns the sorted latencies of the requests that ended in class.
func (s *loadStats) classLatency(class string) []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	sorted := slices.Clone(s.classLatencies[class])
	slices.Sort(sorted)
	return sorted
}

// describeProblems renders the sampled problems for a failure message.
func (s *loadStats) describeProblems() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b bytes.Buffer
	fmt.Fprintf(&b, "%d of %d requests ended wrong; the first %d:\n", s.problemN, s.requests, len(s.problems))
	for _, p := range s.problems {
		b.WriteString("  " + p + "\n")
	}
	return b.String()
}
