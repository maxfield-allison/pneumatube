package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/recording"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

// sampleFiles lists the names in a samples directory by extension.
func sampleFiles(t *testing.T, dir string) (recordings, sources []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		switch filepath.Ext(entry.Name()) {
		case ".json":
			recordings = append(recordings, entry.Name())
		case ".ts":
			sources = append(sources, entry.Name())
		default:
			t.Errorf("unexpected file %s in the samples directory", entry.Name())
		}
	}
	return recordings, sources
}

func TestASampledScriptLeavesItsRecordingAndItsSource(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "samples")
	h := start(t, setup{withDeno: true, samples: &server.Samples{Dir: dir, Every: 1, Keep: 10}})
	session := h.connect(t, "")
	const code = `const u = await get_user({id: 7}); return u.name;`

	r := execute(t, session, code)

	if !r.OK {
		t.Fatalf("reply = %+v, want an ok reply", r)
	}
	recordings, sources := sampleFiles(t, dir)
	if len(recordings) != 1 || len(sources) != 1 || strings.TrimSuffix(recordings[0], ".json") != strings.TrimSuffix(sources[0], ".ts") {
		t.Fatalf("samples = %v and %v, want one recording and its script under one name", recordings, sources)
	}
	trace, err := recording.Load(filepath.Join(dir, recordings[0]))
	if err != nil {
		t.Fatal(err)
	}
	if len(trace.Calls) != 1 || trace.Calls[0].Function != "get_user" || string(trace.Calls[0].Arguments) != `{"id":7}` {
		t.Errorf("recorded calls = %+v, want the one get_user call", trace.Calls)
	}
	source, err := os.ReadFile(filepath.Join(dir, sources[0]))
	if err != nil {
		t.Fatal(err)
	}
	if string(source) != code {
		t.Errorf("source = %q, want the script as it was sent", source)
	}
	for _, name := range append(recordings, sources...) {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v, want 0600", name, info.Mode().Perm())
		}
	}
	script := h.logs.linesWithMsg(t, "script")
	if id, _ := script[0]["request_id"].(string); !strings.HasSuffix(strings.TrimSuffix(recordings[0], ".json"), "-"+id) {
		t.Errorf("sample %s does not end with the request id %s of its log line", recordings[0], id)
	}
}

func TestSamplesTakeTheFirstScriptThenOneInEveryAndKeepTheNewest(t *testing.T) {
	dir := t.TempDir()
	h := start(t, setup{withDeno: true, samples: &server.Samples{Dir: dir, Every: 2, Keep: 2}})
	session := h.connect(t, "")

	// Scripts 1, 3, 5 and 7 are sampled; the two newest of the four stay.
	for range 7 {
		execute(t, session, `return (await get_user({id: 7})).name;`)
	}

	recordings, sources := sampleFiles(t, dir)
	if len(recordings) != 2 || len(sources) != 2 {
		t.Fatalf("samples = %v and %v, want the two newest", recordings, sources)
	}
	if kept := len(h.logs.linesWithMsg(t, "sample kept")); kept != 4 {
		t.Errorf("%d samples were kept over the run, want 4", kept)
	}
}

func TestAFailedScriptAndAViewThatCanWriteLeaveNoSample(t *testing.T) {
	t.Run("failed script", func(t *testing.T) {
		dir := t.TempDir()
		h := start(t, setup{withDeno: true, samples: &server.Samples{Dir: dir, Every: 1, Keep: 10}})

		execute(t, h.connect(t, ""), `await get_user({id: 7}); throw new Error("no");`)

		if recordings, sources := sampleFiles(t, dir); len(recordings)+len(sources) != 0 {
			t.Errorf("samples = %v and %v, want none", recordings, sources)
		}
	})
	t.Run("view that can write", func(t *testing.T) {
		dir := t.TempDir()
		h := start(t, setup{withDeno: true, policy: policy.Config{AllowWrites: []string{"create_item"}}, samples: &server.Samples{Dir: dir, Every: 1, Keep: 10}})

		r := execute(t, h.connect(t, ""), `return (await get_user({id: 7})).name;`)

		if recordings, sources := sampleFiles(t, dir); !r.OK || len(recordings)+len(sources) != 0 {
			t.Errorf("reply ok = %v, samples = %v and %v; want an ok reply and no sample", r.OK, recordings, sources)
		}
	})
}
