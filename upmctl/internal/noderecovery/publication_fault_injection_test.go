//go:build upmctl_test

package noderecovery

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestPublicationFaultInjectorRequiresExactBindingAndAudit(t *testing.T) {
	if os.Getenv("UPMCTL_TEST_PUBLICATION_FAULT_HELPER") == "1" {
		publicationCrashCheckpoint("PREPARED", "env-publication-fault")
		return
	}

	logPath := t.TempDir() + "/fault.jsonl"
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestPublicationFaultInjectorRequiresExactBindingAndAudit$")
	command.Env = append(cleanPublicationFaultEnvironment(os.Environ()),
		"UPMCTL_TEST_PUBLICATION_FAULT_HELPER=1",
		"UPMCTL_TEST_PUBLICATION_FAULT=1",
		"UPMCTL_TEST_ENVIRONMENT_ID=env-publication-fault",
		"UPMCTL_TEST_PUBLICATION_CRASH=PREPARED",
		"UPMCTL_TEST_PUBLICATION_FAULT_LOG="+logPath,
	)
	err := command.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != publicationFaultExitCode {
		t.Fatalf("fault helper error = %v, want exit %d", err, publicationFaultExitCode)
	}

	file, err := os.Open(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	if !scanner.Scan() {
		t.Fatalf("fault audit is empty: %v", scanner.Err())
	}
	var event publicationFaultAuditEvent
	if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event.Event != "PUBLICATION_CRASH_INJECTED" || event.Checkpoint != "PREPARED" || event.EnvironmentID != "env-publication-fault" || event.PID <= 0 || event.Timestamp == "" {
		t.Fatalf("fault audit event = %#v", event)
	}
	if scanner.Scan() {
		t.Fatal("fault audit contains more than one event")
	}
}

func cleanPublicationFaultEnvironment(environment []string) []string {
	clean := make([]string, 0, len(environment))
	for _, value := range environment {
		if strings.HasPrefix(value, "UPMCTL_TEST_PUBLICATION_") || strings.HasPrefix(value, "UPMCTL_TEST_ENVIRONMENT_ID=") {
			continue
		}
		clean = append(clean, value)
	}
	return clean
}
