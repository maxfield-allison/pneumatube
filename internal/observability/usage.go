package observability

import (
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/maxfield-allison/pneumatube/internal/value"
)

// Why a script failed, as a closed set. Whatever a script or an upstream calls its error, the
// metric carries one of these words, so a script's own text can never become a label value.
const (
	// ErrorReference: the script used a name that is no function it may call or variable it made.
	ErrorReference = "reference"
	// ErrorType: the script used a value as something it is not, such as reading a field of text.
	ErrorType = "type"
	// ErrorSyntax: the script could not be parsed, or was not valid text.
	ErrorSyntax = "syntax"
	// ErrorArguments: a call or the execute request had the wrong arguments.
	ErrorArguments = "arguments"
	// ErrorTimeout: the script or one of its calls ran out of time.
	ErrorTimeout = "timeout"
	// ErrorRefused: the server did not run the script: busy, shutting down, or not allowed.
	ErrorRefused = "refused"
	// ErrorUpstream: a call failed because of the upstream, not the script.
	ErrorUpstream = "upstream"
	// ErrorLimit: the script or a result went over a size or call limit.
	ErrorLimit = "limit"
	// ErrorCanceled: the caller went away before the script finished.
	ErrorCanceled = "canceled"
	// ErrorServer: the server could not start or keep the script runner.
	ErrorServer = "server"
	// ErrorUnsupported: the script used a feature the sandbox does not have.
	ErrorUnsupported = "unsupported"
	// ErrorRuntime: the script threw an error that none of the kinds above names.
	ErrorRuntime = "runtime"
	// ErrorOther is the kind of anything not recognized.
	ErrorOther = fallbackLabel
)

var errorKinds = [...]string{
	ErrorReference, ErrorType, ErrorSyntax, ErrorArguments, ErrorTimeout, ErrorRefused, ErrorUpstream,
	ErrorLimit, ErrorCanceled, ErrorServer, ErrorUnsupported, ErrorRuntime, ErrorOther,
}

// Kinds of warning an execute reply carries.
const (
	// WarningNoReturn: the script made calls, returned nothing, and has no return in its text.
	WarningNoReturn = "no_return"
	// WarningPlaceholder: the result holds placeholder text such as "undefined".
	WarningPlaceholder = "placeholder"
	// WarningOther: the reply contains a warning outside the named kinds above.
	WarningOther = fallbackLabel
)

var warningKinds = [...]string{WarningNoReturn, WarningPlaceholder, WarningOther}

// Results of a search and of each name a describe call was given.
const (
	resultHit     = "hit"
	resultEmpty   = "empty"
	resultFound   = "found"
	resultUnknown = "unknown"
)

// Surfaces whose tool-list size is reported.
const (
	// SurfacePneumatube is the tool list the model is given: search, describe and execute, and
	// whatever else the profile exposes.
	SurfacePneumatube = "pneumatube"
	// SurfaceUpstreamDirect is what the same upstream tools would take if they were offered to the
	// model directly.
	SurfaceUpstreamDirect = "upstream_direct"
)

// The two outcomes a script's value series are labeled with, which are also call outcomes.
const (
	outcomeOK    = "ok"
	outcomeError = "error"
)

// Outcomes a call's function series are labeled with: the call outcomes of the operations
// metric. Anything else counts as "other".
var callOutcomes = [...]string{
	outcomeOK, outcomeError, "timeout", "canceled", "unavailable", "too_large", "rejected", "unauthorized", "tool_error", fallbackLabel,
}

const (
	// DefaultFunctionLabelLimit is how many distinct function names get a series of their own.
	DefaultFunctionLabelLimit = 200
	// MaxFunctionLabelLimit is the most an operator may ask for. Each name adds up to ten series.
	MaxFunctionLabelLimit = 1000
	// maxFunctionLabelBytes bounds a name accepted as a label; catalogue names are shorter.
	maxFunctionLabelBytes = 64
	// maxToolListSeries bounds the tool-list gauge: two surfaces for each profile.
	maxToolListSeries = 2 * maxProfiles
)

// UsageConfig tunes the usage and value metrics. The zero value is the default of every setting.
type UsageConfig struct {
	// DisableFunctionLabels turns off the function label of pneumatube_function_calls_total: calls
	// are then counted by outcome alone.
	DisableFunctionLabels bool
	// FunctionLabelLimit is how many distinct function names get a series of their own, first come
	// first served; calls to any further name count under function="other". Zero means
	// DefaultFunctionLabelLimit.
	FunctionLabelLimit int
	// BytesPerToken is the ratio the token estimates use, exposed so a dashboard divides by the
	// same figure the operator chose. Zero means value.DefaultBytesPerToken.
	BytesPerToken float64
	// InputPrice and OutputPrice are the prices of a million input and output tokens, in the
	// operator's currency. Nil leaves the price unreported.
	InputPrice, OutputPrice *float64
}

func (c UsageConfig) validate() error {
	if c.FunctionLabelLimit < 0 || c.FunctionLabelLimit > MaxFunctionLabelLimit {
		return fmt.Errorf("function label limit must be between 1 and %d", MaxFunctionLabelLimit)
	}
	if c.BytesPerToken < 0 || math.IsNaN(c.BytesPerToken) || math.IsInf(c.BytesPerToken, 0) {
		return fmt.Errorf("bytes per token must be finite and positive")
	}
	for _, price := range []*float64{c.InputPrice, c.OutputPrice} {
		if price != nil && (*price < 0 || math.IsNaN(*price) || math.IsInf(*price, 0)) {
			return fmt.Errorf("token prices must be finite and not negative")
		}
	}
	return nil
}

// usage holds the usage and value metrics. Counters are atomic, so recording a script takes no
// lock; only a new function name or a rare tool-list update does.
type usage struct {
	bytesPerToken float64
	inputPrice    *float64
	outputPrice   *float64

	scriptErrors   [len(errorKinds)]atomic.Uint64
	scriptRuns     [len(scriptSources)][len(scriptRunResults)]atomic.Uint64
	warnings       [len(warningKinds)]atomic.Uint64
	search         [2]atomic.Uint64 // hit, empty
	describe       [2]atomic.Uint64 // found, unknown
	discoveryBytes [2]atomic.Uint64 // search, describe

	// The arrays below are indexed by script outcome: 0 for ok, 1 for any failure.
	codeBytes       [2]atomic.Uint64
	upstreamBytes   [2]atomic.Uint64
	returnedBytes   [2]atomic.Uint64
	withheldBytes   [2]atomic.Uint64
	compoundedBytes [2]atomic.Uint64
	replyBytes      [2]*histogram

	turnsAvoided atomic.Uint64
	// turnsSpent counts model turns that did the model no good: a failed script, and each search
	// or describe, by reason: failed_script, discovery.
	turnsSpent     [2]atomic.Uint64
	callsPerScript *histogram
	functions      *functionCounts
	saved          *savedScripts
	peers          handlePeerCounters

	mu       sync.Mutex
	toolList map[toolListKey]int64
}

type toolListKey struct{ profile, surface string }

func newUsage(cfg UsageConfig) *usage {
	limit := cfg.FunctionLabelLimit
	if limit == 0 {
		limit = DefaultFunctionLabelLimit
	}
	bytesPerToken := cfg.BytesPerToken
	if bytesPerToken == 0 {
		bytesPerToken = value.DefaultBytesPerToken
	}
	replyBounds := []int64{256, 512, 1 << 10, 2 << 10, 4 << 10, 8 << 10, 16 << 10, 32 << 10, 64 << 10, 128 << 10}
	return &usage{
		bytesPerToken: bytesPerToken, inputPrice: cfg.InputPrice, outputPrice: cfg.OutputPrice,
		replyBytes:     [2]*histogram{newHistogram(replyBounds), newHistogram(replyBounds)},
		callsPerScript: newHistogram([]int64{0, 1, 2, 3, 5, 8, 13, 21, 34, 50}),
		functions:      newFunctionCounts(limit, !cfg.DisableFunctionLabels),
		saved:          newSavedScripts(),
		toolList:       make(map[toolListKey]int64),
	}
}

// ScriptRecord is what one execute call adds to the usage and value metrics. It holds sizes and
// closed-set words, never script text, arguments or results.
type ScriptRecord struct {
	// OK says the script returned a value.
	OK bool
	// ErrorKind is why a failed script failed: one of the Error constants. Anything else counts
	// as "other". It is ignored when OK is set.
	ErrorKind string
	// Warnings are the kinds of warning the reply carries: Warning constants.
	Warnings []string
	// CodeBytes is the size of the script the model wrote.
	CodeBytes int
	// Ran says the script reached a runner. A refused script spent the model's output tokens but
	// made no calls, so only its code size and error are recorded.
	Ran bool
	// Value is the byte accounting of the script, from value.Account. It is used when Ran is set.
	Value value.Script
}

// RecordScript adds one execute call. It is safe for concurrent use and takes no lock.
func (o *Observer) RecordScript(r ScriptRecord) {
	if o == nil {
		return
	}
	u, outcome := o.usage, outcomeIndex(r.OK)
	u.codeBytes[outcome].Add(uint64(max(r.CodeBytes, 0)))
	if !r.OK {
		u.scriptErrors[indexOf(errorKinds[:], r.ErrorKind)].Add(1)
		u.turnsSpent[0].Add(1)
	}
	for _, kind := range r.Warnings {
		u.warnings[indexOf(warningKinds[:], kind)].Add(1)
	}
	if !r.Ran {
		return
	}
	u.upstreamBytes[outcome].Add(uint64(r.Value.UpstreamBytes))
	u.returnedBytes[outcome].Add(uint64(r.Value.ReturnedBytes))
	u.withheldBytes[outcome].Add(uint64(r.Value.WithheldBytes))
	u.compoundedBytes[outcome].Add(uint64(r.Value.CompoundedBytes))
	u.turnsAvoided.Add(uint64(r.Value.TurnsAvoided(r.OK)))
	u.callsPerScript.observe(int64(r.Value.Calls))
}

// ObserveReply records the size of the text of a script reply as it is sent to the model.
func (o *Observer) ObserveReply(ok bool, bytes int) {
	if o == nil {
		return
	}
	o.usage.replyBytes[outcomeIndex(ok)].observe(int64(bytes))
}

// ObserveSearch records one search: whether it found a function, and the size of the reply.
func (o *Observer) ObserveSearch(hit bool, bytes int) {
	if o == nil {
		return
	}
	o.usage.search[boolIndex(!hit)].Add(1)
	o.usage.turnsSpent[1].Add(1)
	o.usage.discoveryBytes[0].Add(uint64(max(bytes, 0)))
}

// ObserveDescribe records one describe call: how many of the names it was given are functions and
// how many are not, and the size of the reply.
func (o *Observer) ObserveDescribe(found, unknown, bytes int) {
	if o == nil {
		return
	}
	o.usage.turnsSpent[1].Add(1)
	o.usage.describe[0].Add(uint64(max(found, 0)))
	o.usage.describe[1].Add(uint64(max(unknown, 0)))
	o.usage.discoveryBytes[1].Add(uint64(max(bytes, 0)))
}

// CountFunctionCall counts one call to a function of the current catalogue, by how it ended: the
// outcome words of the operations metric. A name that is not a plain catalogue name, or that
// arrives after the limit of distinct names, is counted as "other".
func (o *Observer) CountFunctionCall(function, outcome string) {
	if o == nil {
		return
	}
	o.usage.functions.add(function, indexOf(callOutcomes[:], outcome))
}

// SetToolListBytes records the size of the full tool list for SurfacePneumatube or
// SurfaceUpstreamDirect. The profile is a configured name.
func (o *Observer) SetToolListBytes(profile, surface string, bytes int) {
	if o == nil || (surface != SurfacePneumatube && surface != SurfaceUpstreamDirect) {
		return
	}
	u := o.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	key := toolListKey{profile: o.profileLabel(profile), surface: surface}
	if _, known := u.toolList[key]; !known && len(u.toolList) >= maxToolListSeries {
		return
	}
	u.toolList[key] = int64(max(bytes, 0))
}

func outcomeIndex(ok bool) int { return boolIndex(!ok) }

func boolIndex(b bool) int {
	if b {
		return 1
	}
	return 0
}

// indexOf returns the position of word in the closed list, or that of the last entry, which every
// list ends with as its "other".
func indexOf(list []string, word string) int {
	if i := slices.Index(list, word); i >= 0 {
		return i
	}
	return len(list) - 1
}

// histogram counts values into fixed buckets without a lock. Buckets hold their own counts and are
// made cumulative when written.
type histogram struct {
	bounds  []int64
	buckets []atomic.Uint64
	count   atomic.Uint64
	sum     atomic.Uint64
}

func newHistogram(bounds []int64) *histogram {
	return &histogram{bounds: bounds, buckets: make([]atomic.Uint64, len(bounds))}
}

func (h *histogram) observe(v int64) {
	v = max(v, 0)
	h.count.Add(1)
	h.sum.Add(uint64(v))
	for i, bound := range h.bounds {
		if v <= bound {
			h.buckets[i].Add(1)
			return
		}
	}
}

// write adds the histogram's series under name. labels is the text of the labels the series carry,
// without braces, and may be empty.
func (h *histogram) write(w io.Writer, name, labels string) {
	prefix := labels
	if prefix != "" {
		prefix += ","
	}
	var cumulative uint64
	for i, bound := range h.bounds {
		cumulative += h.buckets[i].Load()
		fmt.Fprintf(w, "%s_bucket{%sle=%q} %d\n", name, prefix, strconv.FormatInt(bound, 10), cumulative)
	}
	count := h.count.Load()
	fmt.Fprintf(w, "%s_bucket{%sle=\"+Inf\"} %d\n", name, prefix, count)
	suffix := ""
	if labels != "" {
		suffix = "{" + labels + "}"
	}
	fmt.Fprintf(w, "%s_sum%s %d\n%s_count%s %d\n", name, suffix, h.sum.Load(), name, suffix, count)
}

type functionKey struct {
	name    string
	outcome int
}

// functionCounts counts calls by function and outcome. It admits at most limit distinct names, so
// the series it can create are bounded by the limit times the outcomes, whatever the catalogue
// holds or a script attempts.
type functionCounts struct {
	labeled bool
	limit   int

	mu     sync.RWMutex
	names  map[string]struct{}
	series map[functionKey]*atomic.Uint64
}

func newFunctionCounts(limit int, labeled bool) *functionCounts {
	return &functionCounts{
		labeled: labeled, limit: limit,
		names: make(map[string]struct{}), series: make(map[functionKey]*atomic.Uint64),
	}
}

// add counts one call. A series that exists is found under a read lock and incremented without
// allocating. A name that is invalid or over the limit is folded into "other" before the lookup, so
// calls to it find the "other" series under the read lock too and never wait for the write lock.
func (f *functionCounts) add(name string, outcome int) {
	f.mu.RLock()
	counter := f.series[functionKey{name: f.fold(name), outcome: outcome}]
	f.mu.RUnlock()
	if counter == nil {
		counter = f.create(name, outcome)
	}
	counter.Add(1)
}

// fold returns the name a call is counted under: the name itself when it has, or may get, a series,
// "other" when it is invalid or the limit of distinct names is reached, and "" when labels are off.
// The caller holds the lock.
func (f *functionCounts) fold(name string) string {
	if !f.labeled {
		return ""
	}
	if _, known := f.names[name]; known {
		return name
	}
	if !validFunctionLabel(name) || len(f.names) >= f.limit {
		return fallbackLabel
	}
	return name
}

// create makes the series for a first call.
func (f *functionCounts) create(name string, outcome int) *atomic.Uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := functionKey{name: f.fold(name), outcome: outcome}
	if f.labeled && key.name != fallbackLabel {
		f.names[key.name] = struct{}{}
	}
	counter, ok := f.series[key]
	if !ok {
		counter = new(atomic.Uint64)
		f.series[key] = counter
	}
	return counter
}

// validFunctionLabel accepts what a catalogue function name can be: lowercase letters, digits and
// underscores, within the bound.
func validFunctionLabel(name string) bool {
	if name == "" || len(name) > maxFunctionLabelBytes {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// writeFamily writes the HELP and TYPE lines of one metric family.
func writeFamily(w io.Writer, name, kind, help string) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
}

// write adds every usage and value family to the scrape. Families with a fixed set of labels list
// every series, zero included, so a rate has a start; the function and tool-list families list
// what has been seen.
func (u *usage) write(w io.Writer) {
	outcomes := [2]string{outcomeOK, outcomeError}

	u.writeScriptRuns(w)
	u.saved.write(w)
	u.peers.write(w)
	writeFamily(w, "pneumatube_script_errors_total", "counter", "Scripts that failed, by why: reference, type, syntax, arguments, timeout, refused, upstream, limit, canceled, server, unsupported, runtime or other.")
	for i, kind := range errorKinds {
		fmt.Fprintf(w, "pneumatube_script_errors_total{kind=%q} %d\n", kind, u.scriptErrors[i].Load())
	}
	writeFamily(w, "pneumatube_warnings_total", "counter", "Warnings added to execute replies, by kind: no_return, placeholder or other.")
	for i, kind := range warningKinds {
		fmt.Fprintf(w, "pneumatube_warnings_total{kind=%q} %d\n", kind, u.warnings[i].Load())
	}
	writeFamily(w, "pneumatube_search_total", "counter", "Search calls, by whether any function matched.")
	fmt.Fprintf(w, "pneumatube_search_total{result=%q} %d\npneumatube_search_total{result=%q} %d\n",
		resultHit, u.search[0].Load(), resultEmpty, u.search[1].Load())
	writeFamily(w, "pneumatube_describe_total", "counter", "Names given to describe, by whether each is a function of the catalogue.")
	fmt.Fprintf(w, "pneumatube_describe_total{result=%q} %d\npneumatube_describe_total{result=%q} %d\n",
		resultFound, u.describe[0].Load(), resultUnknown, u.describe[1].Load())
	writeFamily(w, "pneumatube_discovery_bytes_total", "counter", "Bytes of search and describe replies sent to the model: the cost of finding the functions to call.")
	fmt.Fprintf(w, "pneumatube_discovery_bytes_total{tool=\"search\"} %d\npneumatube_discovery_bytes_total{tool=\"describe\"} %d\n",
		u.discoveryBytes[0].Load(), u.discoveryBytes[1].Load())

	u.writeOutcomeCounter(w, "pneumatube_script_code_bytes_total", "Bytes of script the model wrote, by whether the script returned a value: the output the model spent.", &u.codeBytes, outcomes)
	writeFamily(w, "pneumatube_reply_bytes", "histogram", "Bytes of the script reply text sent to the model, by whether the script returned a value.")
	for i, outcome := range outcomes {
		u.replyBytes[i].write(w, "pneumatube_reply_bytes", "outcome="+strconv.Quote(outcome))
	}
	writeFamily(w, "pneumatube_calls_per_script", "histogram", "Function calls each script that ran made.")
	u.callsPerScript.write(w, "pneumatube_calls_per_script", "")

	u.writeFunctionCalls(w)

	u.writeOutcomeCounter(w, "pneumatube_upstream_value_bytes_total", "Bytes of upstream results that scripts received and kept in the sandbox.", &u.upstreamBytes, outcomes)
	u.writeOutcomeCounter(w, "pneumatube_returned_bytes_total", "Bytes of the values scripts returned to the model.", &u.returnedBytes, outcomes)
	u.writeOutcomeCounter(w, "pneumatube_withheld_bytes_total", "Direct estimate of bytes saved: upstream result bytes minus returned bytes per script, floored at zero. Actual savings depend on the calls a direct client would make.", &u.withheldBytes, outcomes)
	u.writeOutcomeCounter(w, "pneumatube_compounded_withheld_bytes_total", "Estimated bytes saved if direct tool calling rereads each result in every later round, minus the returned value. Overlapping calls share a round. The estimate excludes prompt caching and overhead.", &u.compoundedBytes, outcomes)
	writeFamily(w, "pneumatube_model_turns_avoided_total", "counter", "Gross model turns avoided by successful scripts: one fewer than the rounds of calls of each, where calls that overlapped share a round. Take off pneumatube_model_turns_spent_total for the net.")
	fmt.Fprintf(w, "pneumatube_model_turns_avoided_total %d\n", u.turnsAvoided.Load())
	writeFamily(w, "pneumatube_model_turns_spent_total", "counter", "Model turns that returned no value to the model: one per failed script (reason failed_script) and one per search or describe call (reason discovery).")
	fmt.Fprintf(w, "pneumatube_model_turns_spent_total{reason=\"failed_script\"} %d\npneumatube_model_turns_spent_total{reason=\"discovery\"} %d\n",
		u.turnsSpent[0].Load(), u.turnsSpent[1].Load())

	u.writeToolList(w)
	u.writeValueSettings(w)
}

func (u *usage) writeOutcomeCounter(w io.Writer, name, help string, counters *[2]atomic.Uint64, outcomes [2]string) {
	writeFamily(w, name, "counter", help)
	for i, outcome := range outcomes {
		fmt.Fprintf(w, "%s{outcome=%q} %d\n", name, outcome, counters[i].Load())
	}
}

// writeFunctionCalls writes the per-function counter, sorted by name and outcome.
func (u *usage) writeFunctionCalls(w io.Writer) {
	f := u.functions
	f.mu.RLock()
	keys := make([]functionKey, 0, len(f.series))
	counts := make(map[functionKey]uint64, len(f.series))
	for key, counter := range f.series {
		keys = append(keys, key)
		counts[key] = counter.Load()
	}
	f.mu.RUnlock()
	slices.SortFunc(keys, func(a, b functionKey) int {
		if a.name != b.name {
			if a.name < b.name {
				return -1
			}
			return 1
		}
		return a.outcome - b.outcome
	})
	writeFamily(w, "pneumatube_function_calls_total", "counter", "Calls to each function of the catalogue, by outcome. At most the configured number of names get a series; calls to later names count as function=\"other\". With function labels off the label is absent.")
	for _, key := range keys {
		if key.name == "" {
			fmt.Fprintf(w, "pneumatube_function_calls_total{outcome=%q} %d\n", callOutcomes[key.outcome], counts[key])
			continue
		}
		fmt.Fprintf(w, "pneumatube_function_calls_total{function=%q,outcome=%q} %d\n", key.name, callOutcomes[key.outcome], counts[key])
	}
}

func (u *usage) writeToolList(w io.Writer) {
	u.mu.Lock()
	keys := make([]toolListKey, 0, len(u.toolList))
	sizes := make(map[toolListKey]int64, len(u.toolList))
	for key, size := range u.toolList {
		keys = append(keys, key)
		sizes[key] = size
	}
	u.mu.Unlock()
	slices.SortFunc(keys, func(a, b toolListKey) int {
		if a.profile != b.profile {
			if a.profile < b.profile {
				return -1
			}
			return 1
		}
		if a.surface < b.surface {
			return -1
		}
		if a.surface > b.surface {
			return 1
		}
		return 0
	})
	writeFamily(w, "pneumatube_tool_list_bytes", "gauge", "Bytes of the tool list available to a client, by profile: surface pneumatube is the list Pneumatube sends, upstream_direct is what the same visible upstream tools would take if offered directly.")
	for _, key := range keys {
		fmt.Fprintf(w, "pneumatube_tool_list_bytes{profile=%q,surface=%q} %d\n", key.profile, key.surface, sizes[key])
	}
}

// writeValueSettings exposes the settings the token and cost estimates use, so a dashboard divides
// by the same ratio the operator chose.
func (u *usage) writeValueSettings(w io.Writer) {
	writeFamily(w, "pneumatube_value_bytes_per_token", "gauge", "Bytes per token that value estimates divide by; set by observability.bytes_per_token.")
	fmt.Fprintf(w, "pneumatube_value_bytes_per_token %g\n", u.bytesPerToken)
	writeFamily(w, "pneumatube_value_price_per_million_tokens", "gauge", "Price of a million tokens, in the operator's currency, by direction; absent until set.")
	if u.inputPrice != nil {
		fmt.Fprintf(w, "pneumatube_value_price_per_million_tokens{direction=\"input\"} %g\n", *u.inputPrice)
	}
	if u.outputPrice != nil {
		fmt.Fprintf(w, "pneumatube_value_price_per_million_tokens{direction=\"output\"} %g\n", *u.outputPrice)
	}
}
