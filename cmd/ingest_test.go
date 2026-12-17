package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureErr runs fn and returns what it wrote to stderr.
func captureErr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	os.Stderr = f
	defer func() { os.Stderr = old }()
	fn()
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A source that cannot be read fails the command, but the warning about the
// other source's unpriced models still comes: no later run sees those records
// again.
func TestIngest_AFailingSourceKeepsTheOthersWarning(t *testing.T) {
	home := t.TempDir()
	for _, v := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA"} {
		t.Setenv(v, home)
	}
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	code, bad := filepath.Join(home, "code"), filepath.Join(home, "a-file")
	if err := os.MkdirAll(filepath.Join(code, "p"), 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"assistant","timestamp":"2026-07-01T00:00:00Z","sessionId":"s1","cwd":"/work/x","message":{"id":"msg_1","model":"claude-nosuch-9","usage":{"input_tokens":10,"output_tokens":5}}}` + "\n"
	for path, body := range map[string]string{filepath.Join(code, "p", "s1.jsonl"): line, bad: "x"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	warned := captureErr(t, func() { err = runIngest([]string{"--code-root", code, "--cowork-root", bad}) })
	if err == nil || !strings.Contains(err.Error(), "cowork") {
		t.Errorf("error = %v, want one naming cowork", err)
	}
	if !strings.Contains(warned, "claude-nosuch-9") {
		t.Errorf("no warning about the unpriced model; stderr = %q", warned)
	}
}
