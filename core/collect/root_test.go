package collect

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// forbid makes dir unlistable for the test, and skips where modes don't bind.
func forbid(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("directory modes do not bind here (root, or Windows)")
	}
}

// A root that is there but cannot be read is not an empty one: reporting it as
// empty made a run that read nothing look finished.
func TestDiscover_UnreadableRootIsAnError(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	writeFile(t, filepath.Join(root, "a", "s.jsonl"))

	t.Run("not listable", func(t *testing.T) {
		forbid(t, root)
		if files, err := Discover(root, ""); err == nil {
			t.Errorf("code root: got %d files and no error", len(files))
		}
		if files, err := Discover("", root); err == nil {
			t.Errorf("cowork root: got %d files and no error", len(files))
		}
	})
	t.Run("not a directory", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "projects")
		writeFile(t, file)
		if _, err := Discover(file, ""); err == nil {
			t.Error("a file as the source root must be an error")
		}
	})
}

// A root that does not exist means the product is not installed, and an
// unreadable directory below a readable root is skipped as before.
func TestDiscover_MissingRootAndUnreadableSubtreeAreTolerated(t *testing.T) {
	dir := t.TempDir()
	if files, err := Discover(filepath.Join(dir, "absent"), filepath.Join(dir, "absent2")); err != nil || len(files) != 0 {
		t.Errorf("missing roots: %d files, %v", len(files), err)
	}
	root := filepath.Join(dir, "projects")
	writeFile(t, filepath.Join(root, "open", "s.jsonl"))
	writeFile(t, filepath.Join(root, "shut", "s.jsonl"))
	forbid(t, filepath.Join(root, "shut"))
	files, err := Discover(root, "")
	if err != nil || len(files) != 1 {
		t.Errorf("got %d files, %v; want the one readable transcript", len(files), err)
	}
}

// WalkDir does not enter a root that is itself a symlink, so a linked
// ~/.claude/projects read as empty. Paths stay under the link's own name: they
// are the keys of the ingest offsets.
func TestDiscover_FollowsASymlinkedRoot(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	writeFile(t, filepath.Join(real, "a", "s.jsonl"))
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	files, err := Discover(link, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(link, "a", "s.jsonl"); len(files) != 1 || files[0].Path != want {
		t.Errorf("got %+v, want %s", files, want)
	}
}
