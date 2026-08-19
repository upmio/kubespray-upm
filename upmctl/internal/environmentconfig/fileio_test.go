package environmentconfig

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestReadAndLoadSourceUseStableRegularFiles(t *testing.T) {
	directory := realTempDir(t)
	source := filepath.Join(directory, "source.yaml")
	if err := os.WriteFile(source, []byte(validConfigYAML), 0o644); err != nil {
		t.Fatalf("WriteFile(source): %v", err)
	}

	contents, err := ReadSource(source)
	if err != nil {
		t.Fatalf("ReadSource() error = %v", err)
	}
	if !bytes.Equal(contents, []byte(validConfigYAML)) {
		t.Fatalf("ReadSource() = %q, want original bytes", contents)
	}

	got, err := LoadSource(source)
	if err != nil {
		t.Fatalf("LoadSource() error = %v", err)
	}
	want, err := DecodeYAML([]byte(validConfigYAML))
	if err != nil {
		t.Fatalf("DecodeYAML() setup error = %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadSource() = %#v, want %#v", got, want)
	}
}

func TestReadSourceRejectsUnsafeFileIdentities(t *testing.T) {
	directory := realTempDir(t)
	realSource := filepath.Join(directory, "real.yaml")
	if err := os.WriteFile(realSource, []byte(validConfigYAML), 0o600); err != nil {
		t.Fatalf("WriteFile(real source): %v", err)
	}

	fifo := filepath.Join(directory, "source.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("Mkfifo(): %v", err)
	}
	oversized := filepath.Join(directory, "oversized.yaml")
	if err := os.WriteFile(oversized, []byte("012345"), 0o600); err != nil {
		t.Fatalf("WriteFile(oversized): %v", err)
	}
	invalidUTF8 := filepath.Join(directory, "invalid-utf8.yaml")
	if err := os.WriteFile(invalidUTF8, []byte{0xff, 0xfe}, 0o600); err != nil {
		t.Fatalf("WriteFile(invalid UTF-8): %v", err)
	}
	containsNUL := filepath.Join(directory, "contains-nul.yaml")
	if err := os.WriteFile(containsNUL, append([]byte(validConfigYAML), 0), 0o600); err != nil {
		t.Fatalf("WriteFile(NUL source): %v", err)
	}
	outside := realTempDir(t)
	if err := os.WriteFile(filepath.Join(outside, "source.yaml"), []byte(validConfigYAML), 0o600); err != nil {
		t.Fatalf("WriteFile(outside source): %v", err)
	}
	parentLink := filepath.Join(directory, "linked-parent")
	if err := os.Symlink(outside, parentLink); err != nil {
		t.Fatalf("Symlink(parent): %v", err)
	}
	finalLink := filepath.Join(directory, "source-link.yaml")
	if err := os.Symlink(realSource, finalLink); err != nil {
		t.Fatalf("Symlink(source): %v", err)
	}

	tests := []struct {
		name string
		path string
		read func(string) ([]byte, error)
	}{
		{name: "final symlink", path: finalLink, read: ReadSource},
		{name: "parent symlink", path: filepath.Join(parentLink, "source.yaml"), read: ReadSource},
		{name: "directory", path: directory, read: ReadSource},
		{name: "FIFO", path: fifo, read: ReadSource},
		{name: "device", path: os.DevNull, read: ReadSource},
		{name: "oversized", path: oversized, read: func(path string) ([]byte, error) { return ReadSourceBounded(path, 5) }},
		{name: "invalid UTF-8", path: invalidUTF8, read: ReadSource},
		{name: "NUL byte", path: containsNUL, read: ReadSource},
		{name: "invalid bound", path: realSource, read: func(path string) ([]byte, error) { return ReadSourceBounded(path, 0) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := test.read(test.path); err == nil {
				t.Fatal("ReadSource() error = nil, want source failure")
			} else {
				requireFailure(t, err, FailureSourceUnsafe, ErrSourceUnsafe)
			}
		})
	}
}

func TestLoadSourcePreservesExistingDecoderErrors(t *testing.T) {
	directory := realTempDir(t)
	source := filepath.Join(directory, "invalid.yaml")
	if err := os.WriteFile(source, []byte("unknown: value\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(source): %v", err)
	}
	_, err := LoadSource(source)
	if err == nil {
		t.Fatal("LoadSource() error = nil, want validation error")
	}
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("LoadSource() error = %T %v, want *ValidationError", err, err)
	}
	if FailureOf(err) != nil {
		t.Fatalf("LoadSource() error = %v, must not be reclassified as a file-boundary failure", err)
	}
}

func TestPublishCanonicalWritesPrivateCanonicalJSONAndReadback(t *testing.T) {
	directory := realTempDir(t)
	target := filepath.Join(directory, "environment.json")
	config, err := DecodeYAML([]byte(validConfigYAML))
	if err != nil {
		t.Fatalf("DecodeYAML() setup error = %v", err)
	}
	want, err := CanonicalJSON(config)
	if err != nil {
		t.Fatalf("CanonicalJSON() setup error = %v", err)
	}

	path, err := PublishCanonical(target, config)
	if err != nil {
		t.Fatalf("PublishCanonical() error = %v", err)
	}
	if path != target {
		t.Fatalf("PublishCanonical() path = %q, want %q", path, target)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile(target): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("published bytes = %s, want canonical %s", got, want)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("Stat(target): %v", err)
	}
	if info.Mode().Perm() != CanonicalFileMode {
		t.Fatalf("target mode = %04o, want %04o", info.Mode().Perm(), CanonicalFileMode)
	}
	loaded, err := LoadSource(target)
	if err != nil {
		t.Fatalf("LoadSource(published): %v", err)
	}
	if !reflect.DeepEqual(loaded, config) {
		t.Fatalf("published config = %#v, want %#v", loaded, config)
	}
	assertNoPublicationTemporaryFiles(t, directory)
}

func TestPrepareCanonicalReplacementDoesNotPublish(t *testing.T) {
	directory := realTempDir(t)
	target := filepath.Join(directory, "environment.json")
	config, err := DecodeYAML([]byte(validConfigYAML))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PublishCanonical(target, config); err != nil {
		t.Fatal(err)
	}
	expectedDigest, err := config.Digest()
	if err != nil {
		t.Fatal(err)
	}
	next := config
	next.Spec.Topology.NodeCount++
	prepared, err := PrepareCanonicalReplacement(target, expectedDigest, next)
	if err != nil {
		t.Fatalf("PrepareCanonicalReplacement() error = %v", err)
	}
	current, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(current, prepared.Before) || bytes.Equal(prepared.Before, prepared.After) || prepared.Path != target || prepared.Mode.Perm() != CanonicalFileMode {
		t.Fatalf("prepared replacement = %#v", prepared)
	}
}

func TestPublishWritesExactOpaqueBytes(t *testing.T) {
	directory := realTempDir(t)
	target := filepath.Join(directory, "rendered.json")
	want := []byte("{\n  \"rendered\": true\n}\n")
	path, err := Publish(target, want)
	if err != nil {
		t.Fatalf("Publish() error = %v", err)
	}
	if path != target {
		t.Fatalf("Publish() path = %q, want %q", path, target)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile(target): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("Publish() bytes = %q, want %q", got, want)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("Stat(target): %v", err)
	}
	if info.Mode().Perm() != CanonicalFileMode {
		t.Fatalf("target mode = %04o, want %04o", info.Mode().Perm(), CanonicalFileMode)
	}
}

func TestPublishRejectsUnsafeTargetsAndLeavesNoNewTarget(t *testing.T) {
	directory := realTempDir(t)
	config, err := DecodeJSON([]byte(validConfigJSON))
	if err != nil {
		t.Fatalf("DecodeJSON() setup error = %v", err)
	}

	t.Run("missing parent", func(t *testing.T) {
		target := filepath.Join(directory, "missing", "environment.json")
		_, err := PublishCanonical(target, config)
		requireFailure(t, err, FailureTargetUnsafe, ErrTargetUnsafe)
		if _, statErr := os.Lstat(filepath.Dir(target)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("missing parent was created or could not be inspected: %v", statErr)
		}
	})

	t.Run("symlink parent", func(t *testing.T) {
		outside := realTempDir(t)
		link := filepath.Join(directory, "parent-link")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatalf("Symlink(parent): %v", err)
		}
		target := filepath.Join(link, "environment.json")
		_, err := PublishCanonical(target, config)
		requireFailure(t, err, FailureTargetUnsafe, ErrTargetUnsafe)
		if _, statErr := os.Lstat(filepath.Join(outside, "environment.json")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("symlink parent received a target: %v", statErr)
		}
	})

	t.Run("existing symlink", func(t *testing.T) {
		outside := filepath.Join(realTempDir(t), "outside.json")
		if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
			t.Fatalf("WriteFile(outside): %v", err)
		}
		target := filepath.Join(directory, "target-link.json")
		if err := os.Symlink(outside, target); err != nil {
			t.Fatalf("Symlink(target): %v", err)
		}
		_, err := PublishCanonical(target, config)
		requireFailure(t, err, FailureTargetUnsafe, ErrTargetUnsafe)
		got, readErr := os.ReadFile(outside)
		if readErr != nil || string(got) != "outside" {
			t.Fatalf("outside target changed: bytes=%q err=%v", got, readErr)
		}
	})

	t.Run("existing directory", func(t *testing.T) {
		target := filepath.Join(directory, "target-directory")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatalf("Mkdir(target): %v", err)
		}
		_, err := PublishCanonical(target, config)
		requireFailure(t, err, FailureTargetUnsafe, ErrTargetUnsafe)
	})

	t.Run("existing regular file", func(t *testing.T) {
		target := filepath.Join(directory, "existing.json")
		if err := os.WriteFile(target, []byte("original"), 0o644); err != nil {
			t.Fatalf("WriteFile(target): %v", err)
		}
		_, err := PublishCanonical(target, config)
		requireFailure(t, err, FailureTargetExists, ErrTargetExists)
		got, readErr := os.ReadFile(target)
		if readErr != nil || string(got) != "original" {
			t.Fatalf("existing target changed: bytes=%q err=%v", got, readErr)
		}
	})

	t.Run("canonicalization failure", func(t *testing.T) {
		target := filepath.Join(directory, "invalid.json")
		invalid := config
		invalid.Spec.Topology.NodeCount = 2
		_, err := PublishCanonical(target, invalid)
		if err == nil {
			t.Fatal("PublishCanonical() error = nil, want validation failure")
		}
		var validation *ValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("PublishCanonical() error = %T %v, want validation error", err, err)
		}
		assertPathAbsent(t, target)
	})

	t.Run("oversized opaque content", func(t *testing.T) {
		target := filepath.Join(directory, "oversized.json")
		_, err := Publish(target, bytes.Repeat([]byte("x"), int(DefaultMaxSourceSize)+1))
		requireFailure(t, err, FailurePublish, ErrPublish)
		assertPathAbsent(t, target)
	})
}

func TestConcurrentPublishHasExactlyOneWinnerAndNoTemporaryResidue(t *testing.T) {
	directory := realTempDir(t)
	target := filepath.Join(directory, "environment.json")
	contents := []byte("{\"apiVersion\":\"upmctl.upm.io/v1alpha1\"}\n")
	const writers = 16
	start := make(chan struct{})
	errorsByWriter := make([]error, writers)
	var wait sync.WaitGroup
	for index := range errorsByWriter {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			_, errorsByWriter[index] = Publish(target, contents)
		}(index)
	}
	close(start)
	wait.Wait()

	succeeded, collided := 0, 0
	for _, err := range errorsByWriter {
		switch {
		case err == nil:
			succeeded++
		case FailureOf(err) != nil && FailureOf(err).Code == FailureTargetExists:
			collided++
		default:
			t.Fatalf("concurrent Publish() unexpected error = %v", err)
		}
	}
	if succeeded != 1 || collided != writers-1 {
		t.Fatalf("concurrent results: succeeded=%d collided=%d, want 1/%d", succeeded, collided, writers-1)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile(target): %v", err)
	}
	if !bytes.Equal(got, contents) {
		t.Fatalf("published bytes = %q, want %q", got, contents)
	}
	assertNoPublicationTemporaryFiles(t, directory)
}

func requireFailure(t *testing.T, err error, wantCode FailureCode, wantSentinel error) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s", wantCode)
	}
	failure := FailureOf(err)
	if failure == nil || failure.Code != wantCode {
		t.Fatalf("error = %T %v, want Failure code %s", err, err, wantCode)
	}
	if !errors.Is(err, wantSentinel) {
		t.Fatalf("error = %v, want errors.Is(_, %v)", err, wantSentinel)
	}
}

func assertNoPublicationTemporaryFiles(t *testing.T, directory string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", directory, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".upmctl-environmentconfig-") && strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("publication temporary file was not cleaned up: %q", entry.Name())
		}
	}
}

func assertPathAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("path %q exists or could not be inspected: %v", path, err)
	}
}

// realTempDir eliminates macOS's /var symlink from a t.TempDir path. The
// production boundary intentionally rejects symlinked parents, so tests that
// are exercising valid paths must use the physical directory spelling.
func realTempDir(t *testing.T) string {
	t.Helper()
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks(temp dir): %v", err)
	}
	return directory
}
