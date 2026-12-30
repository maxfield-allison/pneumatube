package server

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/recording"
)

// Samples keeps a recording and the source of some successful scripts, so that an operator can
// audit what scripts returned in real use against what their calls returned. The files hold
// script code, call arguments and call results; the operator chooses the directory and owns it.
type Samples struct {
	// Dir is the directory the samples are written to. It is created when missing.
	Dir string
	// Every samples the first eligible script and then one in this many.
	Every int
	// Keep is how many samples stay; the oldest beyond it are removed.
	Keep int
}

// Limits of the samples settings.
const (
	MaxSamplesEvery = 1_000_000
	MaxSamplesKept  = 1000
)

// sampleName is the name of one sample without its extension: the UTC second it was taken and
// the request id of its script, so that names sort by time and tie to the log.
var sampleName = regexp.MustCompile(`^\d{8}T\d{6}Z-[0-9a-f]{16}$`)

const sampleTraceExt = ".json"

// sampleSourceExt is the extension of a sample's script file for each language.
var sampleSourceExt = map[catalogue.Language]string{
	catalogue.TypeScript: ".ts", catalogue.JavaScript: ".js", catalogue.Python: ".py",
}

func validateSamples(s *Samples) error {
	switch {
	case s == nil:
		return nil
	case s.Dir == "":
		return fmt.Errorf("server: samples need a directory")
	case s.Every < 1 || s.Every > MaxSamplesEvery:
		return fmt.Errorf("server: samples every must be between 1 and %d, got %d", MaxSamplesEvery, s.Every)
	case s.Keep < 1 || s.Keep > MaxSamplesKept:
		return fmt.Errorf("server: samples keep must be between 1 and %d, got %d", MaxSamplesKept, s.Keep)
	}
	return nil
}

// sampler picks scripts and writes their samples. A sample that cannot be written is logged and
// dropped: sampling never changes what a script returns.
type sampler struct {
	cfg    Samples
	logger *slog.Logger

	mu sync.Mutex // guards seen, and serializes writes and pruning
	// seen counts the eligible scripts so far.
	seen int
}

func newSampler(cfg Samples, logger *slog.Logger) (*sampler, error) {
	// The directory is private to the server's user: the samples hold call results.
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("server: creating the samples directory: %w", err)
	}
	return &sampler{cfg: cfg, logger: logger}, nil
}

// readOnly reports whether every function of the view only reads. A script that can write is
// never sampled, because an audit replays a sample and a recording of a write misleads.
func readOnly(visible *catalogue.Catalogue) bool {
	for _, function := range visible.Functions() {
		if function.Class != catalogue.ClassRead || (function.Annotations.Destructive != nil && *function.Annotations.Destructive) {
			return false
		}
	}
	return true
}

// begin counts one eligible script and, when it is this script's turn, opens the capture that
// records its calls. It returns nil when the script is not sampled.
func (s *sampler) begin(requestID string) *sample {
	s.mu.Lock()
	s.seen++
	picked := (s.seen-1)%s.cfg.Every == 0
	s.mu.Unlock()
	if !picked {
		return nil
	}
	base := filepath.Join(s.cfg.Dir, time.Now().UTC().Format("20060102T150405Z")+"-"+requestID)
	capture, err := recording.NewCapture(base + sampleTraceExt)
	if err != nil {
		s.logger.Warn("sample not started", logKeyRequestID, requestID, "error", err)
		return nil
	}
	return &sample{base: base, capture: capture}
}

// sample is one script chosen for sampling.
type sample struct {
	base    string
	capture *recording.Capture
}

// keep writes the sample of a script that succeeded and removes the oldest samples beyond the
// limit. The source is written first, so that a recording never stands without its script.
func (s *sampler) keep(one *sample, requestID string, lang catalogue.Language, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source := one.base + sampleSourceExt[lang]
	if err := os.WriteFile(source, []byte(code), 0o600); err != nil {
		s.logger.Warn("sample not kept", logKeyRequestID, requestID, "error", err)
		return
	}
	if err := one.capture.Publish(); err != nil {
		// Best effort: the source alone is of no use, and prune ignores a file it cannot pair.
		_ = os.Remove(source)
		s.logger.Warn("sample not kept", logKeyRequestID, requestID, "error", err)
		return
	}
	s.logger.Info("sample kept", logKeyRequestID, requestID)
	s.prune()
}

// prune removes the oldest samples beyond the limit. It touches only files named as samples.
func (s *sampler) prune() {
	entries, err := os.ReadDir(s.cfg.Dir)
	if err != nil {
		s.logger.Warn("samples not pruned", "error", err)
		return
	}
	var names []string
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), sampleTraceExt); ok && sampleName.MatchString(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names[:max(0, len(names)-s.cfg.Keep)] {
		for _, ext := range []string{sampleTraceExt, ".ts", ".js", ".py"} {
			if err := os.Remove(filepath.Join(s.cfg.Dir, name+ext)); err != nil && !os.IsNotExist(err) {
				s.logger.Warn("old sample not removed", "error", err)
			}
		}
	}
}
