package testkit

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TreeEntry captures stable filesystem state without retaining file contents.
// Modtimes and ownership are intentionally excluded because they are not
// portable test contracts; permissions, types, sizes, hashes, and links are.
type TreeEntry struct {
	Path       string
	Mode       fs.FileMode
	Size       int64
	SHA256     string
	LinkTarget string
}

type TreeSnapshot struct {
	Root    string
	Exists  bool
	Entries []TreeEntry
}

// TakeTreeSnapshot snapshots root without following symbolic links. A missing
// root is represented by Exists=false and is not an error.
func TakeTreeSnapshot(root string) (TreeSnapshot, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return TreeSnapshot{}, fmt.Errorf("testkit: make tree root absolute: %w", err)
	}
	snapshot := TreeSnapshot{Root: absRoot}
	if _, err := os.Lstat(absRoot); err != nil {
		if os.IsNotExist(err) {
			return snapshot, nil
		}
		return TreeSnapshot{}, fmt.Errorf("testkit: stat tree root: %w", err)
	}
	snapshot.Exists = true

	err = filepath.WalkDir(absRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(absRoot, path)
		if err != nil {
			return err
		}
		treeEntry := TreeEntry{
			Path: filepath.ToSlash(relative),
			Mode: info.Mode(),
			Size: info.Size(),
		}
		switch {
		case info.Mode().IsRegular():
			contents, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			digest := sha256.Sum256(contents)
			treeEntry.SHA256 = fmt.Sprintf("%x", digest)
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			treeEntry.LinkTarget = target
		}
		snapshot.Entries = append(snapshot.Entries, treeEntry)
		return nil
	})
	if err != nil {
		return TreeSnapshot{}, fmt.Errorf("testkit: snapshot tree %q: %w", absRoot, err)
	}
	return snapshot, nil
}

func (s TreeSnapshot) Equal(other TreeSnapshot) bool {
	return len(s.Diff(other)) == 0
}

// Diff returns deterministic, human-readable differences. Root paths are not
// compared, allowing fixture trees at different temporary locations to match.
func (s TreeSnapshot) Diff(other TreeSnapshot) []string {
	if s.Exists != other.Exists {
		return []string{fmt.Sprintf("tree existence changed: %t -> %t", s.Exists, other.Exists)}
	}
	if !s.Exists {
		return nil
	}
	left := make(map[string]TreeEntry, len(s.Entries))
	right := make(map[string]TreeEntry, len(other.Entries))
	paths := make(map[string]struct{}, len(s.Entries)+len(other.Entries))
	for _, entry := range s.Entries {
		left[entry.Path] = entry
		paths[entry.Path] = struct{}{}
	}
	for _, entry := range other.Entries {
		right[entry.Path] = entry
		paths[entry.Path] = struct{}{}
	}
	ordered := make([]string, 0, len(paths))
	for path := range paths {
		ordered = append(ordered, path)
	}
	sort.Strings(ordered)

	var differences []string
	for _, path := range ordered {
		before, beforeOK := left[path]
		after, afterOK := right[path]
		switch {
		case !beforeOK:
			differences = append(differences, fmt.Sprintf("added %s", path))
		case !afterOK:
			differences = append(differences, fmt.Sprintf("removed %s", path))
		case before != after:
			differences = append(differences, fmt.Sprintf("changed %s: %#v -> %#v", path, before, after))
		}
	}
	return differences
}

func (s TreeSnapshot) AssertEqual(t testing.TB, other TreeSnapshot) {
	t.Helper()
	if differences := s.Diff(other); len(differences) != 0 {
		t.Errorf("tree snapshots differ:\n%s", strings.Join(differences, "\n"))
	}
}
