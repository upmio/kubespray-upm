package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func testResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func TestLoadAndVerifyChecksums(t *testing.T) {
	dir := t.TempDir()
	content := []byte("release asset\n")
	digest := sha256.Sum256(content)
	filename := "upmctl_0.1.0_linux_amd64.tar.gz"
	if err := os.WriteFile(filepath.Join(dir, filename), content, 0o644); err != nil {
		t.Fatal(err)
	}
	checksums := hex.EncodeToString(digest[:]) + "  " + filename + "\n"
	path := filepath.Join(dir, checksumFile)
	if err := os.WriteFile(path, []byte(checksums), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := loadChecksums(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyChecksums(dir, entries); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filename), []byte("tampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyChecksums(dir, entries); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("verifyChecksums() error = %v, want checksum mismatch", err)
	}
}

func TestValidateReleaseEntriesRequiresExactPlatformSet(t *testing.T) {
	entries := []checksumEntry{
		{Filename: "upmctl_0.1.1_darwin_arm64.tar.gz"},
		{Filename: "upmctl_0.1.1_linux_amd64.tar.gz"},
		{Filename: "upmctl_0.1.1_linux_arm64.tar.gz"},
		{Filename: "kubespray-upm-bootstrap_0.1.1_linux_amd64.tar.gz"},
	}
	if err := validateReleaseEntries(entries, "0.1.1"); err != nil {
		t.Fatalf("valid release asset set: %v", err)
	}
	entries[3].Filename = "kubespray-upm-bootstrap_0.1.1_linux_arm64.tar.gz"
	if err := validateReleaseEntries(entries, "0.1.1"); err == nil || !strings.Contains(err.Error(), "unexpected release archive") {
		t.Fatalf("unexpected release asset error = %v", err)
	}
}

func TestReadDescriptionIncludesChecksums(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, checksumFile)
	if err := os.WriteFile(path, []byte("abc  package.tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readDescription("", "0.1.0", "upmctl-v0.1.0", "abc123", "http://gitlab/pipeline/1", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# upmctl v0.1.0", "abc123", "upmctl-v0.1.0", "abc  package.tar.gz"} {
		if !strings.Contains(got, want) {
			t.Fatalf("description missing %q: %s", want, got)
		}
	}
}

func TestPublisherUploadsAndCreatesRelease(t *testing.T) {
	dir := t.TempDir()
	assetName := "upmctl_0.1.0_linux_amd64.tar.gz"
	assetPath := filepath.Join(dir, assetName)
	if err := os.WriteFile(assetPath, []byte("asset"), 0o644); err != nil {
		t.Fatal(err)
	}

	var uploaded, created bool
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get("JOB-TOKEN"); got != "secret" {
			t.Errorf("JOB-TOKEN = %q, want secret", got)
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/packages/") && r.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("Accept-Encoding = %q, want identity", r.Header.Get("Accept-Encoding"))
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/"+assetName):
			return testResponse(http.StatusNotFound, ""), nil
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/"+assetName):
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read upload: %v", err)
			}
			if string(body) != "asset" {
				t.Errorf("upload body = %q, want asset", body)
			}
			uploaded = true
			return testResponse(http.StatusCreated, ""), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/releases/upmctl-v0.1.0"):
			return testResponse(http.StatusNotFound, ""), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/releases"):
			var payload releaseRequest
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode release payload: %v", err)
			}
			if payload.TagName != "upmctl-v0.1.0" || payload.Assets == nil || len(payload.Assets.Links) != 1 || payload.Assets.Links[0].Name != assetName {
				t.Errorf("unexpected release payload: %#v", payload)
			}
			created = true
			return testResponse(http.StatusCreated, ""), nil
		default:
			return testResponse(http.StatusNotFound, ""), nil
		}
	})}

	p := &publisher{
		apiBase:    "https://gitlab.example.test/api/v4",
		projectID:  "42",
		token:      "secret",
		client:     client,
		packageURL: "https://gitlab.example.test/api/v4/projects/42/packages/generic/upmctl/0.1.0",
	}
	if err := p.ensurePackage(assetPath, assetName); err != nil {
		t.Fatal(err)
	}
	links := []assetLink{{Name: assetName, URL: p.packageURL + "/" + assetName, LinkType: "package"}}
	if err := p.reconcileRelease("upmctl-v0.1.0", "0.1.0", "generated", links); err != nil {
		t.Fatal(err)
	}
	if !uploaded || !created {
		t.Fatalf("uploaded=%v created=%v, want both true", uploaded, created)
	}
}

func TestPackageDigestRejectsRedirect(t *testing.T) {
	requests := 0
	client := releaseHTTPClient()
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		response := testResponse(http.StatusFound, "")
		response.Header.Set("Location", "https://objects.example.test/release.tar.gz")
		response.Request = r
		return response, nil
	})
	p := &publisher{token: "secret", client: client}
	_, _, err := p.packageDigest("https://gitlab.example.test/package.tar.gz")
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("packageDigest redirect error = %v, want HTTP 302", err)
	}
	if requests != 1 {
		t.Fatalf("redirect requests = %d, want 1", requests)
	}
}

func TestReconcileExistingReleasePreservesDescriptionAndReplacesAllLinks(t *testing.T) {
	var updated releaseRequest
	getCount := 0
	deleted := make(map[string]bool)
	created := make(map[string]bool)
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/releases/upmctl-v0.1.2"):
			getCount++
			if getCount == 1 {
				body := `{"name":"existing","tag_name":"upmctl-v0.1.2","description":"signed notes","assets":{"links":[{"id":1,"name":"README","url":"https://example.test/readme","link_type":"other"},{"id":2,"name":"upmctl_0.1.1_linux_amd64.tar.gz","url":"https://example.test/old","link_type":"package"},{"id":3,"name":"SHA256SUMS","url":"https://example.test/0.1.2/SHA256SUMS","link_type":"package"}]}}`
				return testResponse(http.StatusOK, body), nil
			}
			body := `{"name":"existing","tag_name":"upmctl-v0.1.2","description":"signed notes","assets":{"links":[{"id":3,"name":"SHA256SUMS","url":"https://example.test/0.1.2/SHA256SUMS","link_type":"package"},{"id":4,"name":"kubespray-upm-bootstrap_0.1.2_linux_amd64.tar.gz","url":"https://example.test/0.1.2/bootstrap","link_type":"package"},{"id":5,"name":"upmctl_0.1.2_darwin_arm64.tar.gz","url":"https://example.test/0.1.2/darwin","link_type":"package"},{"id":6,"name":"upmctl_0.1.2_linux_amd64.tar.gz","url":"https://example.test/0.1.2/linux-amd64","link_type":"package"},{"id":7,"name":"upmctl_0.1.2_linux_arm64.tar.gz","url":"https://example.test/0.1.2/linux-arm64","link_type":"package"}]}}`
			return testResponse(http.StatusOK, body), nil
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/assets/links/"):
			deleted[filepath.Base(r.URL.Path)] = true
			return testResponse(http.StatusNoContent, ""), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/assets/links"):
			var link assetLink
			if err := json.NewDecoder(r.Body).Decode(&link); err != nil {
				t.Fatalf("decode link create: %v", err)
			}
			created[link.Name] = true
			return testResponse(http.StatusCreated, ""), nil
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/releases/upmctl-v0.1.2"):
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				t.Fatalf("decode update: %v", err)
			}
			return testResponse(http.StatusOK, ""), nil
		default:
			return testResponse(http.StatusMethodNotAllowed, ""), nil
		}
	})}
	p := &publisher{apiBase: "https://gitlab.example.test/api/v4", projectID: "42", token: "secret", client: client}
	desired := []assetLink{
		{Name: "SHA256SUMS", URL: "https://example.test/0.1.2/SHA256SUMS", LinkType: "package"},
		{Name: "kubespray-upm-bootstrap_0.1.2_linux_amd64.tar.gz", URL: "https://example.test/0.1.2/bootstrap", LinkType: "package"},
		{Name: "upmctl_0.1.2_darwin_arm64.tar.gz", URL: "https://example.test/0.1.2/darwin", LinkType: "package"},
		{Name: "upmctl_0.1.2_linux_amd64.tar.gz", URL: "https://example.test/0.1.2/linux-amd64", LinkType: "package"},
		{Name: "upmctl_0.1.2_linux_arm64.tar.gz", URL: "https://example.test/0.1.2/linux-arm64", LinkType: "package"},
	}
	if err := p.reconcileRelease("upmctl-v0.1.2", "0.1.2", "generated", desired); err != nil {
		t.Fatal(err)
	}
	if updated.Name != "existing" || updated.Description != "signed notes" {
		t.Fatalf("unexpected release update: %#v", updated)
	}
	if updated.Assets != nil {
		t.Fatalf("release update must not send unsupported assets.links: %#v", updated.Assets.Links)
	}
	if !reflect.DeepEqual(deleted, map[string]bool{"1": true, "2": true}) {
		t.Fatalf("deleted links = %#v, want stale link IDs 1 and 2", deleted)
	}
	wantCreated := map[string]bool{
		"kubespray-upm-bootstrap_0.1.2_linux_amd64.tar.gz": true,
		"upmctl_0.1.2_darwin_arm64.tar.gz":                 true,
		"upmctl_0.1.2_linux_amd64.tar.gz":                  true,
		"upmctl_0.1.2_linux_arm64.tar.gz":                  true,
	}
	if !reflect.DeepEqual(created, wantCreated) {
		t.Fatalf("created links = %#v, want %#v", created, wantCreated)
	}
	if getCount != 2 {
		t.Fatalf("release GET count = %d, want initial read and final verification", getCount)
	}
}

func TestPublisherReusesOnlyMatchingPackage(t *testing.T) {
	dir := t.TempDir()
	assetName := "upmctl_0.1.1_linux_amd64.tar.gz"
	assetPath := filepath.Join(dir, assetName)
	if err := os.WriteFile(assetPath, []byte("matching"), 0o644); err != nil {
		t.Fatal(err)
	}
	remote := []byte("matching")
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return testResponse(http.StatusOK, string(remote)), nil
	})}
	p := &publisher{token: "secret", client: client, packageURL: "https://gitlab.example.test/packages"}
	if err := p.ensurePackage(assetPath, assetName); err != nil {
		t.Fatalf("matching package: %v", err)
	}
	remote = []byte("different")
	if err := p.ensurePackage(assetPath, assetName); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("mismatching package error = %v, want checksum mismatch", err)
	}
}

func TestReadDescriptionAppendsProvenanceToReleaseNotes(t *testing.T) {
	dir := t.TempDir()
	notes := filepath.Join(dir, "notes.md")
	checksums := filepath.Join(dir, checksumFile)
	if err := os.WriteFile(notes, []byte("# Release notes\n\nFixed release gating.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(checksums, []byte("abc  package.tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readDescription(notes, "0.1.1", "upmctl-v0.1.1", "def456", "http://gitlab/pipeline/2", checksums)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Release notes", "Fixed release gating.", "## Build provenance", "def456", "abc  package.tar.gz"} {
		if !strings.Contains(got, want) {
			t.Fatalf("description missing %q: %s", want, got)
		}
	}
}
