//go:build upmctl_test

package noderecovery

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const publicationFaultExitCode = 86

type publicationFaultAuditEvent struct {
	Timestamp     string `json:"timestamp"`
	Event         string `json:"event"`
	Checkpoint    string `json:"checkpoint"`
	EnvironmentID string `json:"environmentId"`
	PID           int    `json:"pid"`
}

func init() {
	publicationCrashCheckpoint = func(checkpoint, environmentID string) {
		if os.Getenv("UPMCTL_TEST_PUBLICATION_FAULT") != "1" ||
			os.Getenv("UPMCTL_TEST_ENVIRONMENT_ID") != environmentID ||
			os.Getenv("UPMCTL_TEST_PUBLICATION_CRASH") != checkpoint {
			return
		}
		logPath := os.Getenv("UPMCTL_TEST_PUBLICATION_FAULT_LOG")
		if appendPublicationFaultAudit(logPath, publicationFaultAuditEvent{
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano), Event: "PUBLICATION_CRASH_INJECTED",
			Checkpoint: checkpoint, EnvironmentID: environmentID, PID: os.Getpid(),
		}) != nil {
			return
		}
		os.Exit(publicationFaultExitCode)
	}
}

func appendPublicationFaultAudit(path string, event publicationFaultAuditEvent) error {
	if !filepath.IsAbs(path) {
		return os.ErrInvalid
	}
	entry, err := os.Lstat(path)
	if err != nil || !entry.Mode().IsRegular() || entry.Mode().Perm() != 0o600 || entry.Mode()&os.ModeSymlink != 0 {
		return os.ErrInvalid
	}
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_APPEND|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = syscall.Close(fd)
		return os.ErrInvalid
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(entry, opened) || opened.Mode().Perm() != 0o600 {
		return os.ErrInvalid
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(raw, '\n')); err != nil {
		return err
	}
	return file.Sync()
}
