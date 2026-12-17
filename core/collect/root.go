package collect

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// WalkRoot walks a source root, calling fn for every entry it can read.
//
// A root that does not exist is empty: the product is not installed. A root
// that exists and cannot be read — not listable, not a directory — is an error,
// because "nothing found" would make a run that read nothing look finished.
// Below the root, what cannot be read is skipped and the walk goes on.
//
// The root itself may be a symlink (WalkDir would not enter one). Paths are
// reported under the link's own name, so the ingest offsets keyed by them do
// not change when a directory is moved behind a link.
func WalkRoot(root string, fn func(path string, d fs.DirEntry) error) error {
	if root == "" {
		return nil
	}
	fi, err := os.Stat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read the source root: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("cannot read the source root: %s is not a directory", root)
	}
	start := filepath.Clean(root)
	if li, err := os.Lstat(start); err == nil && li.Mode()&fs.ModeSymlink != 0 {
		start += string(filepath.Separator) // resolves the link; the joined paths below stay clean
	}
	return filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == start {
				return fmt.Errorf("cannot read the source root: %w", err)
			}
			return nil // tolerate unreadable subtrees
		}
		return fn(p, d)
	})
}
