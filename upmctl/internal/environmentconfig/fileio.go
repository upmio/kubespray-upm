package environmentconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultMaxSourceSize bounds one externally supplied EnvironmentConfig.
	// It deliberately applies before decoding, so a malformed or hostile input
	// cannot make the decoder allocate an unbounded amount of memory.
	DefaultMaxSourceSize int64 = 1 << 20

	// CanonicalFileMode is the exact mode used for a configuration created by
	// PublishCanonical. Configuration can contain secret-reference paths, so
	// generated files are private even though secret values are never present.
	CanonicalFileMode os.FileMode = 0o600
)

var (
	// ErrSourceUnsafe reports a source path or source file that cannot be read
	// as a stable, bounded, real regular file.
	ErrSourceUnsafe = errors.New("unsafe environment config source")
	// ErrTargetUnsafe reports a target path or target parent that cannot be
	// trusted for no-overwrite publication.
	ErrTargetUnsafe = errors.New("unsafe environment config target")
	// ErrTargetExists reports the expected immutable-publication collision.
	ErrTargetExists = errors.New("environment config target already exists")
	// ErrPublish reports an I/O failure after a target has passed its safety
	// checks. Callers should surface this as an operational failure, rather
	// than treating it as a validation finding.
	ErrPublish = errors.New("environment config publication failed")
)

// FailureCode is a stable filesystem-boundary classification. Application and
// CLI layers can map these values to their public error envelope without
// parsing a platform-specific syscall message.
type FailureCode string

const (
	FailureSourceUnsafe FailureCode = "SOURCE_UNSAFE"
	FailureTargetUnsafe FailureCode = "TARGET_UNSAFE"
	FailureTargetExists FailureCode = "TARGET_EXISTS"
	FailurePublish      FailureCode = "PUBLISH_FAILED"
)

// Failure is a typed error returned by the safe file boundary. Reason is safe
// to display to an operator: it deliberately does not include source bytes or
// decoded configuration values.
type Failure struct {
	Code   FailureCode
	Reason string
	cause  error
}

func (e *Failure) Error() string {
	if e == nil {
		return "environment config file operation failed"
	}
	if e.Reason == "" {
		return string(e.Code)
	}
	return string(e.Code) + ": " + e.Reason
}

// Unwrap preserves errors.Is support for ErrSourceUnsafe, ErrTargetUnsafe,
// ErrTargetExists, and ErrPublish. The underlying syscall error is purposely
// not exposed because it can carry an unbounded, untrusted path string.
func (e *Failure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// FailureOf returns the typed boundary failure, if any. Decode and validation
// errors intentionally remain their original types so callers can still use
// ValidationError findings directly.
func FailureOf(err error) *Failure {
	var failure *Failure
	if errors.As(err, &failure) {
		return failure
	}
	return nil
}

// ReadSource safely reads one source document using DefaultMaxSourceSize.
// JSON and YAML interpretation is deliberately not performed here; callers
// that need the typed object should use LoadSource.
func ReadSource(path string) ([]byte, error) {
	return ReadSourceBounded(path, DefaultMaxSourceSize)
}

// ReadSourceBounded safely reads one source document while enforcing maxSize.
// The path and every effective parent entry must be real directories, and the
// source itself must be a real regular file. Opening uses O_NOFOLLOW and is
// followed by identity checks before and after the bounded read.
func ReadSourceBounded(path string, maxSize int64) ([]byte, error) {
	if err := validateMaximumSize(maxSize); err != nil {
		return nil, sourceFailure("maximum source size is invalid")
	}
	sourcePath, err := absoluteFilePath(path)
	if err != nil {
		return nil, sourceFailure("source path is not an explicit file path")
	}
	parents, err := inspectParentChain(sourcePath)
	if err != nil {
		return nil, sourceFailure("source parent path is not a stable real directory")
	}
	contents, _, err := readStableRegularFile(sourcePath, maxSize, parents, 0)
	if err != nil {
		return nil, sourceFailure("source is not a stable bounded regular file")
	}
	if !utf8.Valid(contents) || bytes.IndexByte(contents, 0) >= 0 {
		return nil, sourceFailure("source must be valid UTF-8 and contain no NUL bytes")
	}
	return contents, nil
}

// LoadSource safely reads and then decodes one source document using the
// package's existing strict JSON/YAML pipeline. It does not change decoder
// behavior: decode and ValidationError values are returned unchanged.
func LoadSource(path string) (EnvironmentConfig, error) {
	return LoadSourceBounded(path, DefaultMaxSourceSize)
}

// LoadSourceBounded is LoadSource with an explicit source size bound.
func LoadSourceBounded(path string, maxSize int64) (EnvironmentConfig, error) {
	contents, err := ReadSourceBounded(path, maxSize)
	if err != nil {
		return EnvironmentConfig{}, err
	}
	return Decode(contents)
}

// PublishCanonical validates value, encodes compact canonical JSON, and then
// publishes those exact bytes with Publish. It is the normal configuration-init
// path: source YAML/JSON representation is deliberately not preserved.
func PublishCanonical(target string, value EnvironmentConfig) (string, error) {
	canonical, err := CanonicalJSON(value)
	if err != nil {
		// Preserve semantic ValidationError values for callers. This is a
		// configuration error, not a filesystem-boundary error.
		return "", err
	}
	return Publish(target, canonical)
}

// PreparedReplacement is an exact, read-only canonical transition used by
// the node-recovery multi-file publication protocol.
type PreparedReplacement struct {
	Path   string
	Mode   os.FileMode
	Before []byte
	After  []byte
	Digest string
}

// PrepareCanonicalReplacement validates the same semantic and filesystem CAS
// basis as ReplaceCanonical but performs no write.
func PrepareCanonicalReplacement(target, expectedDigest string, value EnvironmentConfig) (PreparedReplacement, error) {
	canonical, err := CanonicalJSON(value)
	if err != nil {
		return PreparedReplacement{}, err
	}
	actualDigest, err := value.Digest()
	if err != nil {
		return PreparedReplacement{}, err
	}
	targetPath, err := absoluteFilePath(target)
	if err != nil {
		return PreparedReplacement{}, targetFailure("target path is not an explicit file path")
	}
	parents, err := inspectParentChain(targetPath)
	if err != nil {
		return PreparedReplacement{}, targetFailure("target parent path must be a stable real directory")
	}
	info, err := os.Lstat(targetPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != CanonicalFileMode {
		return PreparedReplacement{}, targetFailure("target must be an existing private regular file")
	}
	old, _, err := readStableRegularFile(targetPath, DefaultMaxSourceSize, parents, CanonicalFileMode)
	if err != nil {
		return PreparedReplacement{}, targetFailure("target changed or is not a stable private regular file")
	}
	oldValue, err := Decode(old)
	if err != nil {
		return PreparedReplacement{}, targetFailure("target does not contain a valid EnvironmentConfig")
	}
	oldDigest, err := oldValue.Digest()
	if err != nil || oldDigest != expectedDigest {
		return PreparedReplacement{}, targetFailure("target digest changed since the audited Plan boundary")
	}
	return PreparedReplacement{Path: targetPath, Mode: info.Mode().Perm(), Before: old, After: canonical, Digest: actualDigest}, nil
}

// ReplaceCanonical atomically replaces an existing private canonical
// EnvironmentConfig after proving that the caller's expected digest still
// names the bytes on disk. It is intentionally narrower than a general file
// writer: the target must already be a real 0600 regular file, its parent
// chain must remain stable, and the replacement is canonical JSON produced by
// this package. This is used only for the audited node topology count update.
func ReplaceCanonical(target, expectedDigest string, value EnvironmentConfig) (string, error) {
	canonical, err := CanonicalJSON(value)
	if err != nil {
		return "", err
	}
	actualDigest, err := value.Digest()
	if err != nil {
		return "", err
	}
	targetPath, err := absoluteFilePath(target)
	if err != nil {
		return "", targetFailure("target path is not an explicit file path")
	}
	parents, err := inspectParentChain(targetPath)
	if err != nil {
		return "", targetFailure("target parent path must be a stable real directory")
	}
	info, err := os.Lstat(targetPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != CanonicalFileMode {
		return "", targetFailure("target must be an existing private regular file")
	}
	old, _, err := readStableRegularFile(targetPath, DefaultMaxSourceSize, parents, CanonicalFileMode)
	if err != nil {
		return "", targetFailure("target changed or is not a stable private regular file")
	}
	oldValue, err := Decode(old)
	if err != nil {
		return "", targetFailure("target does not contain a valid EnvironmentConfig")
	}
	oldDigest, err := oldValue.Digest()
	if err != nil || oldDigest != expectedDigest {
		return "", targetFailure("target digest changed since the audited Plan boundary")
	}
	if bytes.Equal(old, canonical) {
		return targetPath, nil
	}
	if err := parents.verify(); err != nil {
		return "", targetFailure("target parent changed before replacement")
	}
	temporary, err := os.CreateTemp(parents.parent, ".upmctl-environmentconfig-replace-*.tmp")
	if err != nil {
		return "", publishFailure("create same-directory temporary configuration")
	}
	temporaryPath := temporary.Name()
	temporaryInfo, infoErr := temporary.Stat()
	closed := false
	defer func() {
		if !closed {
			_ = temporary.Close()
		}
		if temporaryInfo != nil {
			removeIfSamePrivateFile(temporaryPath, temporaryInfo, parents)
		}
	}()
	if infoErr != nil || temporaryInfo == nil || !temporaryInfo.Mode().IsRegular() {
		return "", publishFailure("inspect temporary configuration")
	}
	if err := temporary.Chmod(CanonicalFileMode); err != nil {
		return "", publishFailure("set temporary configuration permissions")
	}
	if err := writeAll(temporary, canonical); err != nil {
		return "", publishFailure("write temporary configuration")
	}
	if err := temporary.Sync(); err != nil {
		return "", publishFailure("sync temporary configuration")
	}
	if err := temporary.Close(); err != nil {
		closed = true
		return "", publishFailure("close temporary configuration")
	}
	closed = true
	currentInfo, err := os.Lstat(targetPath)
	if err != nil || !os.SameFile(info, currentInfo) {
		return "", targetFailure("target identity changed during replacement")
	}
	current, _, err := readStableRegularFile(targetPath, DefaultMaxSourceSize, parents, CanonicalFileMode)
	if err != nil || !bytes.Equal(current, old) {
		return "", targetFailure("target content changed during replacement")
	}
	if err := os.Rename(temporaryPath, targetPath); err != nil {
		return "", publishFailure("publish configuration replacement")
	}
	if err := parents.sync(); err != nil {
		return "", publishFailure("sync configuration parent directory")
	}
	readBack, _, err := readStableRegularFile(targetPath, DefaultMaxSourceSize, parents, CanonicalFileMode)
	if err != nil || !bytes.Equal(readBack, canonical) {
		return "", publishFailure("configuration replacement failed strict readback")
	}
	return actualDigest, nil
}

// Publish atomically creates target with exactly contents, without decoding or
// otherwise interpreting them. It is useful to an application layer that has
// already used the strict decoder and selected its own deterministic renderer.
// Callers that need canonical JSON should use PublishCanonical.
//
// target's parent must already exist as a real directory; this function never
// creates directories. Publication writes a private same-directory temporary
// file, fsyncs it, validates its exact bytes, publishes with a hard link,
// fsyncs the directory, removes the temporary link, fsyncs again, and finally
// performs a strict readback. Concurrent calls for the same target have
// exactly one success.
func Publish(target string, contents []byte) (string, error) {
	if int64(len(contents)) > DefaultMaxSourceSize {
		return "", publishFailure("published contents exceed the maximum supported size")
	}

	targetPath, err := absoluteFilePath(target)
	if err != nil {
		return "", targetFailure("target path is not an explicit file path")
	}
	parents, err := inspectParentChain(targetPath)
	if err != nil {
		return "", targetFailure("target parent path must already be a stable real directory")
	}
	if err := ensureTargetAbsent(targetPath); err != nil {
		return "", err
	}

	temporary, err := os.CreateTemp(parents.parent, ".upmctl-environmentconfig-*.tmp")
	if err != nil {
		return "", publishFailure("create same-directory temporary configuration")
	}
	temporaryPath := temporary.Name()
	temporaryInfo, infoErr := temporary.Stat()
	temporaryClosed := false
	defer func() {
		if !temporaryClosed {
			_ = temporary.Close()
		}
		if temporaryInfo != nil {
			removeIfSamePrivateFile(temporaryPath, temporaryInfo, parents)
		}
	}()
	if infoErr != nil || !temporaryInfo.Mode().IsRegular() {
		return "", publishFailure("inspect temporary configuration")
	}
	if err := parents.verify(); err != nil {
		return "", targetFailure("target parent changed while preparing publication")
	}
	if err := temporary.Chmod(CanonicalFileMode); err != nil {
		return "", publishFailure("set temporary configuration permissions")
	}
	if err := writeAll(temporary, contents); err != nil {
		return "", publishFailure("write temporary configuration")
	}
	if err := temporary.Sync(); err != nil {
		return "", publishFailure("sync temporary configuration")
	}
	if err := temporary.Close(); err != nil {
		temporaryClosed = true
		return "", publishFailure("close temporary configuration")
	}
	temporaryClosed = true

	written, stableTemporaryInfo, err := readStableRegularFile(temporaryPath, DefaultMaxSourceSize, parents, CanonicalFileMode)
	if err != nil || !bytes.Equal(written, contents) {
		return "", publishFailure("temporary configuration failed strict readback")
	}
	temporaryInfo = stableTemporaryInfo
	if err := parents.verify(); err != nil {
		return "", targetFailure("target parent changed before publication")
	}
	if err := ensureTargetAbsent(targetPath); err != nil {
		return "", err
	}
	if err := os.Link(temporaryPath, targetPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", targetCollisionFailure(targetPath)
		}
		return "", publishFailure("publish canonical configuration without overwrite")
	}

	// From this point a failure must attempt to remove only the inode we just
	// published. A concurrent replacement is deliberately left untouched.
	published := true
	defer func() {
		if published {
			return
		}
		removeIfSamePrivateFile(targetPath, temporaryInfo, parents)
	}()
	if err := parents.sync(); err != nil {
		published = false
		return "", publishFailure("sync target directory after publication")
	}
	if err := removeIfSamePrivateFile(temporaryPath, temporaryInfo, parents); err != nil {
		published = false
		return "", publishFailure("remove temporary configuration after publication")
	}
	if err := parents.sync(); err != nil {
		published = false
		return "", publishFailure("sync target directory after temporary cleanup")
	}
	readBack, _, err := readStableRegularFile(targetPath, DefaultMaxSourceSize, parents, CanonicalFileMode)
	if err != nil || !bytes.Equal(readBack, contents) {
		published = false
		return "", publishFailure("published configuration failed strict readback")
	}
	return targetPath, nil
}

func sourceFailure(reason string) error {
	return newFailure(FailureSourceUnsafe, reason)
}

func targetFailure(reason string) error {
	return newFailure(FailureTargetUnsafe, reason)
}

func publishFailure(reason string) error {
	return newFailure(FailurePublish, reason)
}

func newFailure(code FailureCode, reason string) error {
	return &Failure{Code: code, Reason: reason, cause: failureSentinel(code)}
}

func failureSentinel(code FailureCode) error {
	switch code {
	case FailureSourceUnsafe:
		return ErrSourceUnsafe
	case FailureTargetUnsafe:
		return ErrTargetUnsafe
	case FailureTargetExists:
		return ErrTargetExists
	case FailurePublish:
		return ErrPublish
	default:
		return ErrPublish
	}
}

func validateMaximumSize(maxSize int64) error {
	if maxSize <= 0 || maxSize == int64(^uint64(0)>>1) {
		return errors.New("invalid maximum size")
	}
	return nil
}

func absoluteFilePath(value string) (string, error) {
	if value == "" || value == "-" || value == "." || value == ".." || containsControlCharacter(value) {
		return "", errors.New("not an explicit file path")
	}
	if strings.HasSuffix(value, string(os.PathSeparator)) {
		return "", errors.New("file path ends with a separator")
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", err
	}
	absolute = filepath.Clean(absolute)
	base := filepath.Base(absolute)
	if base == "." || base == string(os.PathSeparator) || base == "" {
		return "", errors.New("not an explicit file path")
	}
	return absolute, nil
}

func containsControlCharacter(value string) bool {
	for _, character := range value {
		if unicode.IsControl(character) {
			return true
		}
	}
	return false
}

type pathIdentity struct {
	path string
	info os.FileInfo
}

// parentChain records every effective parent component. Revalidating every
// component, rather than only the immediate parent, rejects paths that cross a
// symlinked ancestor and detects a parent replacement between checks.
type parentChain struct {
	parent  string
	entries []pathIdentity
}

func inspectParentChain(filePath string) (parentChain, error) {
	parent := filepath.Dir(filePath)
	reversed := make([]pathIdentity, 0, 8)
	for current := parent; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return parentChain{}, fmt.Errorf("inspect parent: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return parentChain{}, errors.New("parent is not a real directory")
		}
		reversed = append(reversed, pathIdentity{path: current, info: info})
		next := filepath.Dir(current)
		if next == current {
			break
		}
	}
	entries := make([]pathIdentity, len(reversed))
	for index := range reversed {
		entries[len(reversed)-1-index] = reversed[index]
	}
	return parentChain{parent: parent, entries: entries}, nil
}

func (parents parentChain) verify() error {
	if parents.parent == "" || len(parents.entries) == 0 {
		return errors.New("parent chain is empty")
	}
	for _, expected := range parents.entries {
		current, err := os.Lstat(expected.path)
		if err != nil {
			return fmt.Errorf("inspect parent: %w", err)
		}
		if current.Mode()&os.ModeSymlink != 0 || !current.IsDir() || !os.SameFile(expected.info, current) {
			return errors.New("parent directory identity changed")
		}
	}
	return nil
}

func (parents parentChain) sync() error {
	if err := parents.verify(); err != nil {
		return err
	}
	directory, err := os.Open(parents.parent)
	if err != nil {
		return err
	}
	defer directory.Close()
	opened, err := directory.Stat()
	if err != nil {
		return err
	}
	if err := parents.verify(); err != nil {
		return err
	}
	immediate := parents.entries[len(parents.entries)-1].info
	if !opened.IsDir() || !os.SameFile(immediate, opened) {
		return errors.New("target directory identity changed while opening")
	}
	if err := directory.Sync(); err != nil {
		return err
	}
	return parents.verify()
}

func ensureTargetAbsent(targetPath string) error {
	info, err := os.Lstat(targetPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return targetFailure("inspect target path")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return targetFailure("target path exists but is not a real regular file")
	}
	return newFailure(FailureTargetExists, "target file already exists")
}

func targetCollisionFailure(targetPath string) error {
	info, err := os.Lstat(targetPath)
	if err != nil {
		return publishFailure("target collision could not be inspected")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return targetFailure("target collision is not a real regular file")
	}
	return newFailure(FailureTargetExists, "target file was created concurrently")
}

// readStableRegularFile opens path without following its final component,
// reads no more than maxSize bytes, and proves that both the file and every
// parent directory retained their identity for the duration of the read.
// requiredMode is zero for source files and CanonicalFileMode for generated
// temporary/final files.
func readStableRegularFile(path string, maxSize int64, parents parentChain, requiredMode os.FileMode) ([]byte, os.FileInfo, error) {
	if err := validateMaximumSize(maxSize); err != nil {
		return nil, nil, err
	}
	before, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if err := validateRegularFile(before, maxSize, requiredMode); err != nil {
		return nil, nil, err
	}
	if err := parents.verify(); err != nil {
		return nil, nil, err
	}

	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = syscall.Close(fd)
		return nil, nil, errors.New("open returned an invalid descriptor")
	}
	opened, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if !os.SameFile(before, opened) {
		_ = file.Close()
		return nil, nil, errors.New("file identity changed while opening")
	}
	if err := validateRegularFile(opened, maxSize, requiredMode); err != nil {
		_ = file.Close()
		return nil, nil, err
	}

	contents, readErr := io.ReadAll(io.LimitReader(file, maxSize+1))
	finalOpened, statErr := file.Stat()
	current, currentErr := os.Lstat(path)
	parentErr := parents.verify()
	closeErr := file.Close()
	if readErr != nil {
		return nil, nil, readErr
	}
	if statErr != nil || currentErr != nil || parentErr != nil || closeErr != nil {
		return nil, nil, errors.New("file readback could not be completed safely")
	}
	if int64(len(contents)) > maxSize || !os.SameFile(opened, finalOpened) || !os.SameFile(finalOpened, current) ||
		finalOpened.Size() != int64(len(contents)) || validateRegularFile(finalOpened, maxSize, requiredMode) != nil ||
		validateRegularFile(current, maxSize, requiredMode) != nil {
		return nil, nil, errors.New("file identity changed while reading")
	}
	return contents, opened, nil
}

func validateRegularFile(info os.FileInfo, maxSize int64, requiredMode os.FileMode) error {
	if info == nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("not a real regular file")
	}
	if requiredMode != 0 && info.Mode().Perm() != requiredMode {
		return errors.New("file permissions are unsafe")
	}
	if info.Size() < 0 || info.Size() > maxSize {
		return errors.New("file exceeds maximum size")
	}
	return nil
}

func writeAll(file *os.File, contents []byte) error {
	for len(contents) > 0 {
		written, err := file.Write(contents)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		contents = contents[written:]
	}
	return nil
}

// removeIfSamePrivateFile removes path only if it still names the exact private
// inode that this invocation created. It is intentionally conservative: if a
// concurrent actor replaced the path, their file is never removed.
func removeIfSamePrivateFile(path string, expected os.FileInfo, parents parentChain) error {
	if expected == nil {
		return nil
	}
	if err := parents.verify(); err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if current.Mode()&os.ModeSymlink != 0 || !current.Mode().IsRegular() || current.Mode().Perm() != CanonicalFileMode || !os.SameFile(expected, current) {
		return errors.New("refuse to remove a replaced file")
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return parents.sync()
}
