package testkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTreeSnapshotDetectsContentModeLinkAndTreeChanges(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "nested")
	if err := os.Mkdir(directory, 0o750); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(directory, "state.json")
	if err := os.WriteFile(file, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "current")
	if err := os.Symlink("nested/state.json", link); err != nil {
		t.Fatal(err)
	}

	before, err := TakeTreeSnapshot(root)
	if err != nil {
		t.Fatalf("TakeTreeSnapshot(before) error = %v", err)
	}
	unchanged, err := TakeTreeSnapshot(root)
	if err != nil {
		t.Fatalf("TakeTreeSnapshot(unchanged) error = %v", err)
	}
	if !before.Equal(unchanged) {
		t.Fatalf("unchanged diff = %v", before.Diff(unchanged))
	}

	if err := os.WriteFile(file, []byte("after"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "added"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}

	after, err := TakeTreeSnapshot(root)
	if err != nil {
		t.Fatalf("TakeTreeSnapshot(after) error = %v", err)
	}
	diff := strings.Join(before.Diff(after), "\n")
	for _, want := range []string{"added added", "changed current", "changed nested/state.json"} {
		if !strings.Contains(diff, want) {
			t.Errorf("Diff() = %q, want %q", diff, want)
		}
	}
}

func TestTreeSnapshotHandlesMissingTreesAndIgnoresRootPath(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "missing")
	missing, err := TakeTreeSnapshot(missingPath)
	if err != nil {
		t.Fatalf("TakeTreeSnapshot(missing) error = %v", err)
	}
	if missing.Exists || len(missing.Entries) != 0 {
		t.Fatalf("missing snapshot = %#v", missing)
	}

	leftRoot := t.TempDir()
	rightRoot := t.TempDir()
	for _, root := range []string{leftRoot, rightRoot} {
		if err := os.WriteFile(filepath.Join(root, "same"), []byte("contents"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	left, err := TakeTreeSnapshot(leftRoot)
	if err != nil {
		t.Fatal(err)
	}
	right, err := TakeTreeSnapshot(rightRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !left.Equal(right) {
		t.Fatalf("equivalent roots differ: %v", left.Diff(right))
	}

	existing, err := TakeTreeSnapshot(leftRoot)
	if err != nil {
		t.Fatal(err)
	}
	if diff := missing.Diff(existing); len(diff) != 1 || !strings.Contains(diff[0], "existence") {
		t.Fatalf("missing/existing Diff() = %v", diff)
	}
}
