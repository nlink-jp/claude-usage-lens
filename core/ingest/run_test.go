package ingest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nlink-jp/claude-usage-lens/core/model"
	"github.com/nlink-jp/claude-usage-lens/core/platform"
	"github.com/nlink-jp/claude-usage-lens/core/pricing"
	"github.com/nlink-jp/claude-usage-lens/core/store"
)

const transcriptLine = `{"type":"assistant","timestamp":"2026-07-01T00:00:00Z","sessionId":"s1","cwd":"/work/x","message":{"id":"msg_1","model":"claude-opus-5","usage":{"input_tokens":10,"output_tokens":5}}}` + "\n"

const auditLine = `{"type":"result","uuid":"u1","session_id":"c1","_audit_timestamp":"2026-07-01T00:00:00Z","modelUsage":{"claude-opus-5":{"inputTokens":7,"outputTokens":3,"costUSD":0.5}}}` + "\n"

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// sourceTrees builds one code transcript and one cowork audit log.
func sourceTrees(t *testing.T) platform.Roots {
	t.Helper()
	dir := t.TempDir()
	roots := platform.Roots{CodeRoot: filepath.Join(dir, "projects"), CoworkRoot: filepath.Join(dir, "cowork")}
	write(t, filepath.Join(roots.CodeRoot, "p", "s1.jsonl"), transcriptLine)
	write(t, filepath.Join(roots.CoworkRoot, "c1", "audit.jsonl"), auditLine)
	return roots
}

func emptyStore(t *testing.T) store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "usage.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// A root that cannot be read fails the run and names the source, and the other
// source is still ingested.
func TestRun_UnreadableRootFailsAndTheOtherSourceIsIngested(t *testing.T) {
	for _, broken := range []model.Source{model.SourceCode, model.SourceCowork} {
		t.Run(string(broken), func(t *testing.T) {
			roots := sourceTrees(t)
			bad := filepath.Join(t.TempDir(), "a-file")
			write(t, bad, "x")
			if broken == model.SourceCode {
				roots.CodeRoot = bad
			} else {
				roots.CoworkRoot = bad
			}
			st := emptyStore(t)
			res, err := Run(st, roots, pricing.Default(), "h", nil)
			if err == nil || !strings.Contains(err.Error(), string(broken)+": ") {
				t.Errorf("error = %v, want one naming %s", err, broken)
			}
			if res.NewRecords != 1 {
				t.Errorf("new records = %d, want the other source's 1", res.NewRecords)
			}
		})
	}
}

// A root that does not exist is a product that is not installed.
func TestRun_MissingRootIsNotAnError(t *testing.T) {
	roots := sourceTrees(t)
	roots.CoworkRoot = filepath.Join(t.TempDir(), "absent")
	if _, err := Run(emptyStore(t), roots, pricing.Default(), "h", nil); err != nil {
		t.Error(err)
	}
}
