package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMergeLinksReplacesByNameAndSorts(t *testing.T) {
	got := mergeLinks(
		[]assetLink{{Name: "SHA256SUMS", URL: "old"}, {Name: "README", URL: "readme"}},
		[]assetLink{{Name: "SHA256SUMS", URL: "new", LinkType: "package"}, {Name: "linux", URL: "linux"}},
	)
	want := []assetLink{
		{Name: "README", URL: "readme"},
		{Name: "SHA256SUMS", URL: "new", LinkType: "package"},
		{Name: "linux", URL: "linux"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeLinks() = %#v, want %#v", got, want)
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("JOB-TOKEN"); got != "secret" {
			t.Errorf("JOB-TOKEN = %q, want secret", got)
		}
		switch {
		case r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, "/"+assetName):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/"+assetName):
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read upload: %v", err)
			}
			if string(body) != "asset" {
				t.Errorf("upload body = %q, want asset", body)
			}
			uploaded = true
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/releases/upmctl-v0.1.0"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/releases"):
			var payload releaseRequest
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode release payload: %v", err)
			}
			if payload.TagName != "upmctl-v0.1.0" || len(payload.Assets.Links) != 1 || payload.Assets.Links[0].Name != assetName {
				t.Errorf("unexpected release payload: %#v", payload)
			}
			created = true
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	p := &publisher{
		apiBase:    server.URL + "/api/v4",
		projectID:  "42",
		token:      "secret",
		client:     server.Client(),
		packageURL: server.URL + "/api/v4/projects/42/packages/generic/upmctl/0.1.0",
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
