package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/maxfield-allison/pneumatube/internal/clientbench"
)

// cacheUse is what the runs of one arm, model and record size read from the cache.
type cacheUse struct {
	runs, withForeign, foreign, input int
	// preambles counts the runs by what their first request read.
	preambles map[int]int
}

// cacheCommand reads the raw outputs beside a results file again and shows, per model, record
// size and arm, whether any run read what another run had put in the cache.
func cacheCommand(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New("cache needs one results file")
	}
	f, err := clientbench.Load(args[0])
	if err != nil {
		return err
	}
	uses := map[string]*cacheUse{}
	for _, saved := range f.Runs {
		run, err := readRaw(filepath.Join(filepath.Dir(args[0]), saved.Raw), saved.Cell)
		if err != nil {
			return err
		}
		key := fmt.Sprintf("| %s | %d | %d | %s", run.Model, run.ExtraTools, run.ChainPad, run.Arm)
		u := uses[key]
		if u == nil {
			u = &cacheUse{preambles: map[int]int{}}
			uses[key] = u
		}
		u.runs++
		if foreign := clientbench.ReusedFromElsewhere(run.Requests); foreign > 0 {
			u.withForeign++
			u.foreign += foreign
		}
		for _, r := range run.Requests {
			u.input += r.Input + r.CacheRead + r.CacheWrite
		}
		if len(run.Requests) > 0 {
			u.preambles[run.Requests[0].CacheRead]++
		}
	}
	fmt.Fprintln(stdout, "| model | added tools | pad | arm | runs | runs reading another run's cache | tokens so read | input tokens | first request's cache read: runs |")
	fmt.Fprintln(stdout, "| --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, key := range slices.Sorted(maps.Keys(uses)) {
		u := uses[key]
		fmt.Fprintf(stdout, "%s | %d | %d | %d | %d | %v |\n", key, u.runs, u.withForeign, u.foreign, u.input, u.preambles)
	}
	return nil
}

func readRaw(path string, cell clientbench.Cell) (clientbench.Run, error) {
	run := clientbench.Run{Cell: cell}
	raw, err := os.Open(path)
	if err != nil {
		return run, fmt.Errorf("reading a raw output: %w", err)
	}
	// Opened for reading, so a close error loses nothing.
	defer func() { _ = raw.Close() }()
	if err := clientbench.ParseClaude(raw, &run); err != nil {
		return run, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return run, nil
}
