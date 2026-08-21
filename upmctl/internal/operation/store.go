package operation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/controlstate"
)

const (
	operationsDirectory    = "operations/by-id"
	headerFilename         = "operation.json"
	maxStoredOperationSize = int64(1 << 20)
	maxStoredJournalSize   = int64(1 << 20)
	maxJournalEntries      = 4096
)

var (
	journalFilenamePattern = regexp.MustCompile(`^[0-9]{8}\.json$`)
	ErrOperationExists     = errors.New("operation already exists")
	ErrOperationNotFound   = errors.New("operation not found")
	ErrJournalConflict     = errors.New("operation journal conflict")
	ErrOperationTerminal   = errors.New("operation is terminal")
	operationMutexes       sync.Map
)

type artifactStore interface {
	Publish(relativeDir, filename string, contents []byte, maxSize int64) (string, error)
	Read(relativeDir, filename string, maxSize int64) ([]byte, error)
	List(relativeDir string) ([]string, error)
}

// Store persists operation artifacts beneath one canonical workspace.
// Cross-process writers must also hold the environment lock; the package-wide
// mutex serializes all Store instances in this process for the same workspace.
type Store struct {
	state     artifactStore
	workspace string
	initErr   error
}

func NewStore(workspace string) *Store {
	result := &Store{state: controlstate.New(workspace)}
	if workspace == "" {
		result.initErr = fmt.Errorf("%w: workspace is empty", controlstate.ErrUnsafe)
		return result
	}
	absolute, err := filepath.Abs(workspace)
	if err != nil {
		result.initErr = fmt.Errorf("%w: resolve workspace: %v", controlstate.ErrUnsafe, err)
		return result
	}
	result.workspace = filepath.Clean(absolute)
	return result
}

func newStoreWithArtifacts(workspace string, state artifactStore) *Store {
	return &Store{workspace: filepath.Clean(workspace), state: state}
}

func (s *Store) Save(value Operation) (string, error) {
	if err := s.ready(); err != nil {
		return "", err
	}
	if err := ValidateCurrentContract(value); err != nil {
		return "", fmt.Errorf("validate operation before saving: %w", err)
	}
	contents, err := encodeOperation(value)
	if err != nil {
		return "", err
	}
	decoded, err := decodeOperation(contents)
	if err != nil || decoded.OperationID != value.OperationID {
		if err != nil {
			return "", err
		}
		return "", errors.New("encoded operation identity changed")
	}
	path, err := s.state.Publish(operationDirectory(value.OperationID), headerFilename, contents, maxStoredOperationSize)
	if errors.Is(err, controlstate.ErrExists) {
		return "", fmt.Errorf("%w: %s", ErrOperationExists, value.OperationID)
	}
	return path, err
}

func (s *Store) Read(operationID string) (Operation, error) {
	if err := s.ready(); err != nil {
		return Operation{}, err
	}
	if err := validateOperationID(operationID); err != nil {
		return Operation{}, err
	}
	contents, err := s.state.Read(operationDirectory(operationID), headerFilename, maxStoredOperationSize)
	if err != nil {
		if s.safelyMissing(operationDirectory(operationID), headerFilename) {
			return Operation{}, fmt.Errorf("%w: %s", ErrOperationNotFound, operationID)
		}
		return Operation{}, err
	}
	value, err := decodeOperation(contents)
	if err != nil {
		return Operation{}, err
	}
	if value.OperationID != operationID {
		return Operation{}, fmt.Errorf("stored operationId %q does not match storage key %q", value.OperationID, operationID)
	}
	return value, nil
}

// Append atomically publishes the next journal event. It validates the full
// prospective projection before publication, so a rejected transition never
// creates a durable invalid tail.
func (s *Store) Append(operationID string, attempt int, recordedAt time.Time, payload JournalPayload) (JournalEntry, string, error) {
	if err := s.ready(); err != nil {
		return JournalEntry{}, "", err
	}
	if err := validateOperationID(operationID); err != nil {
		return JournalEntry{}, "", err
	}
	mutex := mutexFor(s.workspace + "\x00" + operationID)
	mutex.Lock()
	defer mutex.Unlock()
	operation, err := s.Read(operationID)
	if err != nil {
		return JournalEntry{}, "", err
	}
	entries, err := s.readJournal(operation)
	if err != nil {
		return JournalEntry{}, "", err
	}
	if len(entries) >= maxJournalEntries {
		return JournalEntry{}, "", fmt.Errorf("journal exceeds maximum entry count")
	}
	if len(entries) > 0 {
		if terminal, ok := entries[len(entries)-1].Payload.(OperationTerminal); ok && terminal.Status != "PARTIAL" && terminal.Status != "INTERRUPTED" {
			return JournalEntry{}, "", ErrOperationTerminal
		}
	}
	var previous *string
	if len(entries) > 0 {
		value := entries[len(entries)-1].EntryDigest
		previous = &value
	}
	entry, err := NewJournalEntry(operation, attempt, len(entries)+1, previous, recordedAt, payload)
	if err != nil {
		return JournalEntry{}, "", err
	}
	prospective := append(append([]JournalEntry(nil), entries...), entry)
	if _, err := BuildInspection(operation, prospective, recordedAt); err != nil {
		return JournalEntry{}, "", fmt.Errorf("reject journal transition: %w", err)
	}
	contents, err := encodeJournalEntry(entry)
	if err != nil {
		return JournalEntry{}, "", err
	}
	path, err := s.state.Publish(journalDirectory(operationID), journalFilename(entry.Sequence), contents, maxStoredJournalSize)
	if errors.Is(err, controlstate.ErrExists) {
		return JournalEntry{}, "", fmt.Errorf("%w: sequence %d", ErrJournalConflict, entry.Sequence)
	}
	if err != nil {
		return JournalEntry{}, "", err
	}
	readBack, err := s.readJournal(operation)
	if err != nil {
		return entry, path, fmt.Errorf("journal event published but verified readback failed: %w", err)
	}
	if len(readBack) != len(prospective) || readBack[len(readBack)-1].EntryDigest != entry.EntryDigest {
		return entry, path, fmt.Errorf("journal event published but verified readback changed")
	}
	return entry, path, nil
}

func (s *Store) Inspect(operationID string, checkedAt time.Time) (Inspection, error) {
	operation, err := s.Read(operationID)
	if err != nil {
		return Inspection{}, err
	}
	entries, err := s.readJournal(operation)
	if err != nil {
		return Inspection{}, err
	}
	return BuildInspection(operation, entries, checkedAt)
}

func (s *Store) readJournal(operation Operation) ([]JournalEntry, error) {
	directory := journalDirectory(operation.OperationID)
	names, err := s.state.List(directory)
	if err != nil {
		if s.safelyMissingDirectory(directory) {
			return []JournalEntry{}, nil
		}
		return nil, err
	}
	if len(names) > maxJournalEntries {
		return nil, fmt.Errorf("journal exceeds maximum entry count")
	}
	entries := make([]JournalEntry, 0, len(names))
	for index, name := range names {
		if !journalFilenamePattern.MatchString(name) {
			return nil, fmt.Errorf("unexpected journal entry %q", name)
		}
		sequence, err := strconv.Atoi(strings.TrimSuffix(name, ".json"))
		if err != nil || sequence != index+1 || name != journalFilename(index+1) {
			return nil, fmt.Errorf("journal filename sequence is not contiguous at %q", name)
		}
		contents, err := s.state.Read(directory, name, maxStoredJournalSize)
		if err != nil {
			return nil, err
		}
		entry, err := decodeJournalEntry(contents, operation)
		if err != nil {
			return nil, fmt.Errorf("read journal entry %q: %w", name, err)
		}
		if entry.Sequence != sequence {
			return nil, fmt.Errorf("journal entry %q sequence does not match filename", name)
		}
		entries = append(entries, entry)
	}
	if _, err := BuildInspection(operation, entries, time.Now().UTC()); err != nil {
		return nil, err
	}
	return entries, nil
}

func (s *Store) ready() error {
	if s == nil || s.state == nil {
		return fmt.Errorf("%w: operation store is nil", controlstate.ErrUnsafe)
	}
	return s.initErr
}
func validateOperationID(value string) error {
	if !operationIDPattern.MatchString(value) {
		return fmt.Errorf("invalid operation ID %q", value)
	}
	return nil
}
func operationDirectory(id string) string { return operationsDirectory + "/" + id }
func journalDirectory(id string) string   { return operationDirectory(id) + "/journal" }
func journalFilename(sequence int) string { return fmt.Sprintf("%08d.json", sequence) }
func mutexFor(key string) *sync.Mutex {
	value, _ := operationMutexes.LoadOrStore(key, &sync.Mutex{})
	return value.(*sync.Mutex)
}

func (s *Store) safelyMissing(relativeDir, filename string) bool {
	missing, safe := s.directoryMissing(relativeDir)
	if !safe {
		return false
	}
	if missing {
		return true
	}
	_, err := os.Lstat(filepath.Join(s.workspace, ".upmctl", filepath.FromSlash(relativeDir), filename))
	return errors.Is(err, os.ErrNotExist)
}
func (s *Store) safelyMissingDirectory(relativeDir string) bool {
	missing, safe := s.directoryMissing(relativeDir)
	return safe && missing
}
func (s *Store) directoryMissing(relativeDir string) (missing, safe bool) {
	info, err := os.Lstat(s.workspace)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, false
	}
	segments := strings.Split(relativeDir, "/")
	current := s.workspace
	all := append([]string{".upmctl"}, segments...)
	for _, segment := range all {
		current = filepath.Join(current, segment)
		info, err = os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return true, true
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != 0o700 {
			return false, false
		}
	}
	return false, true
}
