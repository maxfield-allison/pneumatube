// Package observability records bounded operation metrics and optional OpenTelemetry spans.
package observability

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/health"
)

const (
	maxProfiles   = 64
	exportTimeout = 2 * time.Second
	fallbackLabel = "other"
)

var profileName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Config makes both profile cardinality and the trace destination explicit.
type Config struct {
	Profiles      []string
	TraceEndpoint string
	// Usage tunes the usage and value metrics. Its zero value is the default.
	Usage UsageConfig
}

// Observer owns its metrics and tracer without changing process-wide telemetry.
type Observer struct {
	profiles  map[string]bool
	tracer    trace.Tracer
	provider  *sdktrace.TracerProvider
	transport *http.Transport
	mu        sync.Mutex
	series    map[labels]measurement
	queue     map[queueLabels]measurement
	busy      map[busyLabels]uint64
	// refreshes counts what became of each call the upstream did not know the tool of, by result.
	refreshes map[string]uint64
	// healthSource, when set, supplies the gauges and counters of the health record at each scrape.
	healthSource func() health.Snapshot
	// usage holds the lock-free usage and value metrics.
	usage *usage
}

type labels struct {
	profile, language, operation, outcome string
}

// queueLabels name one series of the queue-wait histogram.
type queueLabels struct{ profile, result string }

// busyLabels name one series of the busy counter.
type busyLabels struct{ profile, reason string }

type measurement struct {
	count   uint64
	seconds float64
	buckets [9]uint64
}

// New constructs an observer. Exporting spans requires an explicit endpoint.
func New(ctx context.Context, cfg Config) (*Observer, error) {
	if err := ValidateTraceEndpoint(cfg.TraceEndpoint); err != nil {
		return nil, err
	}
	if len(cfg.Profiles) > maxProfiles {
		return nil, fmt.Errorf("observability accepts at most %d profile names", maxProfiles)
	}
	if err := cfg.Usage.validate(); err != nil {
		return nil, fmt.Errorf("observability usage settings: %w", err)
	}
	o := &Observer{
		profiles:  make(map[string]bool, len(cfg.Profiles)),
		tracer:    noop.NewTracerProvider().Tracer("github.com/maxfield-allison/pneumatube/internal/observability"),
		series:    make(map[labels]measurement),
		queue:     make(map[queueLabels]measurement),
		busy:      make(map[busyLabels]uint64),
		refreshes: make(map[string]uint64),
		usage:     newUsage(cfg.Usage),
	}
	for _, name := range cfg.Profiles {
		if !profileName.MatchString(name) || o.profiles[name] {
			return nil, fmt.Errorf("observability profile names must be unique configuration names")
		}
		o.profiles[name] = true
	}
	if cfg.TraceEndpoint == "" {
		return o, nil
	}
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: exportTimeout}).DialContext,
		TLSHandshakeTimeout: exportTimeout, ResponseHeaderTimeout: exportTimeout,
		MaxIdleConns: 4, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second,
	}
	client := &http.Client{
		Timeout: exportTimeout, Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	exporter, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(cfg.TraceEndpoint),
		otlptracehttp.WithHTTPClient(client),
		otlptracehttp.WithHeaders(map[string]string{}),
		otlptracehttp.WithCompression(otlptracehttp.NoCompression),
		otlptracehttp.WithEncoding(otlptracehttp.EncodingJSON),
		otlptracehttp.WithTimeout(exportTimeout),
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
	)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, fmt.Errorf("create trace exporter: %w", err)
	}
	o.provider = sdktrace.NewTracerProvider(
		sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", "pneumatube"))),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithRawSpanLimits(sdktrace.SpanLimits{
			AttributeValueLengthLimit: 64, AttributeCountLimit: 4,
			EventCountLimit: 0, LinkCountLimit: 0,
		}),
		sdktrace.WithBatcher(exporter,
			sdktrace.WithMaxQueueSize(128), sdktrace.WithMaxExportBatchSize(32),
			sdktrace.WithBatchTimeout(250*time.Millisecond), sdktrace.WithExportTimeout(exportTimeout),
		),
	)
	o.tracer = o.provider.Tracer("github.com/maxfield-allison/pneumatube/internal/observability")
	o.transport = transport
	return o, nil
}

// ValidateTraceEndpoint checks an optional explicit OTLP HTTP destination.
func ValidateTraceEndpoint(address string) error {
	if address == "" {
		return nil
	}
	endpoint, err := url.Parse(address)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" ||
		endpoint.ForceQuery || strings.Contains(address, "#") {
		return fmt.Errorf("trace endpoint must be an explicit HTTP or HTTPS URL without credentials, query or fragment")
	}
	return nil
}

// Operation is one started script or call. End is safe to call more than once.
type Operation struct {
	observer *Observer
	labels   labels
	started  time.Time
	span     trace.Span
	once     sync.Once
}

// StartScript starts a span and timer for one script.
func (o *Observer) StartScript(ctx context.Context, profile, language string) (context.Context, *Operation) {
	return o.start(ctx, profile, language, "script")
}

// StartCall starts a nested span. Pass the parent script's returned context.
func (o *Observer) StartCall(ctx context.Context, profile, language string) (context.Context, *Operation) {
	return o.start(ctx, profile, language, "call")
}

func (o *Observer) start(ctx context.Context, profile, language, operation string) (context.Context, *Operation) {
	profile = o.profileLabel(profile)
	switch language {
	case "typescript", "javascript", "python":
	default:
		language = fallbackLabel
	}
	label := labels{profile: profile, language: language, operation: operation}
	ctx, span := o.tracer.Start(ctx, "pneumatube."+operation,
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attribute.String("pneumatube.profile", profile),
			attribute.String("pneumatube.language", language), attribute.String("pneumatube.operation", operation)),
	)
	return ctx, &Operation{observer: o, labels: label, started: time.Now(), span: span}
}

// End records the normalized outcome and elapsed seconds exactly once.
func (o *Operation) End(outcome string) {
	o.once.Do(func() {
		o.labels.outcome = normalizedOutcome(outcome)
		seconds := time.Since(o.started).Seconds()
		o.observer.mu.Lock()
		m := o.observer.series[o.labels]
		m.count++
		m.seconds += seconds
		for i, limit := range durationBounds() {
			if seconds <= limit {
				m.buckets[i]++
			}
		}
		o.observer.series[o.labels] = m
		o.observer.mu.Unlock()
		o.span.SetAttributes(attribute.String("pneumatube.outcome", o.labels.outcome))
		if o.labels.outcome != "ok" {
			o.span.SetStatus(codes.Error, o.labels.outcome)
		}
		o.span.End()
	})
}

func normalizedOutcome(outcome string) string {
	switch outcome {
	case outcomeOK, "timeout", "refused", "canceled", "unavailable",
		string(guidance.KindTooLarge), string(guidance.KindRejected), string(guidance.KindUnauthorized), string(guidance.KindToolError):
		return outcome
	case outcomeError, "script_error", "invalid_script_result", "invalid_result", "code_too_large", "invalid_code", "runner_died":
		return "error"
	default:
		return fallbackLabel
	}
}

// Results of a wait in the queue for a script slot, and the reasons a script is refused as busy.
// Anything else is recorded as "other".
const (
	QueueGranted  = "granted"
	QueueTimeout  = "timeout"
	QueueCanceled = "canceled"
	QueueShutdown = "shutdown"

	BusyNoQueue      = "no_queue"
	BusyQueueFull    = "queue_full"
	BusyQueueTimeout = "queue_timeout"
)

// ObserveQueueWait records how long one script waited in the queue for a slot and how the wait
// ended: one of the Queue constants.
func (o *Observer) ObserveQueueWait(profile, result string, wait time.Duration) {
	switch result {
	case QueueGranted, QueueTimeout, QueueCanceled, QueueShutdown:
	default:
		result = fallbackLabel
	}
	key := queueLabels{profile: o.profileLabel(profile), result: result}
	seconds := wait.Seconds()
	o.mu.Lock()
	defer o.mu.Unlock()
	m := o.queue[key]
	m.count++
	m.seconds += seconds
	for i, limit := range durationBounds() {
		if seconds <= limit {
			m.buckets[i]++
		}
	}
	o.queue[key] = m
}

// CountBusy records one script refused as busy, for one of the Busy constants.
func (o *Observer) CountBusy(profile, reason string) {
	switch reason {
	case BusyNoQueue, BusyQueueFull, BusyQueueTimeout:
	default:
		reason = fallbackLabel
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.busy[busyLabels{profile: o.profileLabel(profile), reason: reason}]++
}

// Results of the catalogue refresh that a call to a tool the upstream did not know sets off.
const (
	// RefreshRan: the call started a refresh, and it worked.
	RefreshRan = "refreshed"
	// RefreshFailed: the call started a refresh, and it failed.
	RefreshFailed = "failed"
	// RefreshJoined: a refresh the same kind of call had started was already running, so the call
	// waited for it.
	RefreshJoined = "joined"
	// RefreshLimited: a refresh ran too recently, so none ran.
	RefreshLimited = "limited"
)

// CountUnknownToolRefresh records one call the upstream answered with "unknown tool", and what the
// server did about it: one of the Refresh constants.
func (o *Observer) CountUnknownToolRefresh(result string) {
	switch result {
	case RefreshRan, RefreshFailed, RefreshJoined, RefreshLimited:
	default:
		result = fallbackLabel
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.refreshes[result]++
}

// SetHealthSource makes the metrics handler also report the health record: the state of each
// upstream, the age and size of its catalogue, the counts of credential refusals, replaced sessions
// and repeated reads, and the script slots. source is called at each scrape and must be safe for
// concurrent use. Nil stops the report.
func (o *Observer) SetHealthSource(source func() health.Snapshot) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.healthSource = source
}

func (o *Observer) profileLabel(profile string) string {
	if o.profiles[profile] {
		return profile
	}
	return fallbackLabel
}

// Shutdown flushes and closes the owned trace provider within ctx's deadline.
func (o *Observer) Shutdown(ctx context.Context) error {
	if o.provider == nil {
		return nil
	}
	defer o.transport.CloseIdleConnections()
	shutdownCtx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()
	return o.provider.Shutdown(shutdownCtx)
}

func durationBounds() [9]float64 {
	return [9]float64{0.005, 0.025, 0.1, 0.5, 1, 5, 10, 30, 60}
}

// Handler exposes only this observer's metrics using Prometheus text format.
func (o *Observer) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		o.mu.Lock()
		snapshot := make(map[labels]measurement, len(o.series))
		keys := make([]labels, 0, len(o.series))
		for key, value := range o.series {
			snapshot[key] = value
			keys = append(keys, key)
		}
		queue, busy, refreshes, source := maps.Clone(o.queue), maps.Clone(o.busy), maps.Clone(o.refreshes), o.healthSource
		o.mu.Unlock()
		slices.SortFunc(keys, func(a, b labels) int {
			return strings.Compare(a.text(), b.text())
		})
		fmt.Fprintln(w, "# HELP pneumatube_operations_total Completed script and nested-call operations.")
		fmt.Fprintln(w, "# TYPE pneumatube_operations_total counter")
		for _, key := range keys {
			fmt.Fprintf(w, "pneumatube_operations_total{%s} %d\n", key.text(), snapshot[key].count)
		}
		fmt.Fprintln(w, "# HELP pneumatube_operation_duration_seconds Script and nested-call duration in seconds.")
		fmt.Fprintln(w, "# TYPE pneumatube_operation_duration_seconds histogram")
		for _, key := range keys {
			m := snapshot[key]
			for i, limit := range durationBounds() {
				fmt.Fprintf(w, "pneumatube_operation_duration_seconds_bucket{%s,le=%q} %d\n",
					key.text(), strconv.FormatFloat(limit, 'g', -1, 64), m.buckets[i])
			}
			fmt.Fprintf(w, "pneumatube_operation_duration_seconds_bucket{%s,le=%q} %d\n", key.text(), "+Inf", m.count)
			fmt.Fprintf(w, "pneumatube_operation_duration_seconds_sum{%s} %g\n", key.text(), m.seconds)
			fmt.Fprintf(w, "pneumatube_operation_duration_seconds_count{%s} %d\n", key.text(), m.count)
		}
		writeQueueMetrics(w, queue, busy)
		fmt.Fprintln(w, "# HELP pneumatube_unknown_tool_refresh_total Calls the upstream did not know the tool of, by what the server did: refreshed the catalogue, failed to, joined a refresh already running, or held back because one ran recently.")
		fmt.Fprintln(w, "# TYPE pneumatube_unknown_tool_refresh_total counter")
		for _, result := range slices.Sorted(maps.Keys(refreshes)) {
			fmt.Fprintf(w, "pneumatube_unknown_tool_refresh_total{result=%q} %d\n", result, refreshes[result])
		}
		o.usage.write(w)
		if source != nil {
			o.writeHealthMetrics(w, source())
		}
	})
}

// writeQueueMetrics writes the queue-wait histogram and the busy counter, series sorted by label.
func writeQueueMetrics(w io.Writer, queue map[queueLabels]measurement, busy map[busyLabels]uint64) {
	fmt.Fprintln(w, "# HELP pneumatube_script_queue_wait_seconds Time scripts waited in the queue for a free slot, by how the wait ended.")
	fmt.Fprintln(w, "# TYPE pneumatube_script_queue_wait_seconds histogram")
	for _, key := range slices.SortedFunc(maps.Keys(queue), func(a, b queueLabels) int { return strings.Compare(a.text(), b.text()) }) {
		m := queue[key]
		for i, limit := range durationBounds() {
			fmt.Fprintf(w, "pneumatube_script_queue_wait_seconds_bucket{%s,le=%q} %d\n", key.text(), strconv.FormatFloat(limit, 'g', -1, 64), m.buckets[i])
		}
		fmt.Fprintf(w, "pneumatube_script_queue_wait_seconds_bucket{%s,le=%q} %d\n", key.text(), "+Inf", m.count)
		fmt.Fprintf(w, "pneumatube_script_queue_wait_seconds_sum{%s} %g\n", key.text(), m.seconds)
		fmt.Fprintf(w, "pneumatube_script_queue_wait_seconds_count{%s} %d\n", key.text(), m.count)
	}
	fmt.Fprintln(w, "# HELP pneumatube_script_busy_total Scripts refused as busy, by why no slot could be had.")
	fmt.Fprintln(w, "# TYPE pneumatube_script_busy_total counter")
	for _, key := range slices.SortedFunc(maps.Keys(busy), func(a, b busyLabels) int { return strings.Compare(a.text(), b.text()) }) {
		fmt.Fprintf(w, "pneumatube_script_busy_total{%s} %d\n", key.text(), busy[key])
	}
}

func (l queueLabels) text() string {
	return "profile=" + strconv.Quote(l.profile) + ",result=" + strconv.Quote(l.result)
}

func (l busyLabels) text() string {
	return "profile=" + strconv.Quote(l.profile) + ",reason=" + strconv.Quote(l.reason)
}

func (l labels) text() string {
	return "profile=" + strconv.Quote(l.profile) + ",language=" + strconv.Quote(l.language) +
		",operation=" + strconv.Quote(l.operation) + ",outcome=" + strconv.Quote(l.outcome)
}

// writeHealthMetrics writes the gauges and counters of the health record. Upstream and profile names
// come from the configuration, so the series are as many as the configuration has names.
func (o *Observer) writeHealthMetrics(w io.Writer, snap health.Snapshot) {
	family := func(name, kind, help string) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	family("pneumatube_upstream_state", "gauge", "Whether the upstream is in the state: 1 for its current state, 0 for each other.")
	for _, u := range snap.Upstreams {
		for _, state := range health.States() {
			fmt.Fprintf(w, "pneumatube_upstream_state{upstream=%s,state=%s} %d\n", strconv.Quote(u.Name), strconv.Quote(string(state)), boolToInt(u.State == state))
		}
	}
	family("pneumatube_upstream_catalogue_age_seconds", "gauge", "Seconds since the last good read of the upstream's tool list; absent before the first.")
	for _, u := range snap.Upstreams {
		if u.Catalogue.AgeSeconds != nil {
			fmt.Fprintf(w, "pneumatube_upstream_catalogue_age_seconds{upstream=%s} %d\n", strconv.Quote(u.Name), *u.Catalogue.AgeSeconds)
		}
	}
	family("pneumatube_upstream_tools", "gauge", "Tools the last good read of the upstream's tool list returned.")
	for _, u := range snap.Upstreams {
		fmt.Fprintf(w, "pneumatube_upstream_tools{upstream=%s} %d\n", strconv.Quote(u.Name), u.Catalogue.Tools)
	}
	family("pneumatube_script_slots_limit", "gauge", "How many scripts may run at once, across every profile.")
	fmt.Fprintf(w, "pneumatube_script_slots_limit %d\n", snap.Server.Slots.Limit)
	family("pneumatube_script_slots_in_use", "gauge", "Script slots in use, by profile.")
	for _, p := range snap.Server.Profiles {
		fmt.Fprintf(w, "pneumatube_script_slots_in_use{profile=%s} %d\n", strconv.Quote(o.profileLabel(p.Name)), p.InUse)
	}
	family("pneumatube_script_slots_waiting", "gauge", "Scripts waiting in the queue for a slot, by profile.")
	for _, p := range snap.Server.Profiles {
		fmt.Fprintf(w, "pneumatube_script_slots_waiting{profile=%s} %d\n", strconv.Quote(o.profileLabel(p.Name)), p.Waiting)
	}
	counters := []struct {
		name, help string
		value      func(health.Upstream) uint64
	}{
		{"pneumatube_upstream_credential_refusals_total", "Calls and listings the upstream refused for their credential, which could not be renewed.", func(u health.Upstream) uint64 { return u.CredentialRefusals }},
		{"pneumatube_upstream_session_replacements_total", "Sessions replaced by a new one after the connection broke.", func(u health.Upstream) uint64 { return u.SessionReplaced }},
		{"pneumatube_upstream_read_retries_total", "Reads sent again after their connection failed.", func(u health.Upstream) uint64 { return u.ReadRetries }},
	}
	for _, c := range counters {
		family(c.name, "counter", c.help)
		for _, u := range snap.Upstreams {
			fmt.Fprintf(w, "%s{upstream=%s} %d\n", c.name, strconv.Quote(u.Name), c.value(u))
		}
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
