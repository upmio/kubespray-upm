package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type closeTrackingBody struct {
	closed *bool
}

func (b closeTrackingBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b closeTrackingBody) Close() error {
	*b.closed = true
	return nil
}

func testResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func testCandidateProvenance() releaseCandidateProvenance {
	return releaseCandidateProvenance{
		CandidateID:    "sha256:" + strings.Repeat("a", sha256.Size*2),
		ManifestSHA256: strings.Repeat("b", sha256.Size*2),
	}
}

func testManagedReleaseLinks(version, packageURL string) []assetLink {
	names := []string{
		checksumFile,
		releaseCandidateFile,
		"kubespray-upm-bootstrap_" + version + "_linux_amd64.tar.gz",
		"upmctl_" + version + "_darwin_arm64.tar.gz",
		"upmctl_" + version + "_linux_amd64.tar.gz",
		"upmctl_" + version + "_linux_arm64.tar.gz",
	}
	links := make([]assetLink, 0, len(names))
	for _, name := range names {
		links = append(links, assetLink{Name: name, URL: packageURL + "/" + name, LinkType: "package"})
	}
	return links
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

func TestReleaseAssetFilesIncludesCandidateManifest(t *testing.T) {
	entries := []checksumEntry{
		{Filename: "upmctl_0.1.3_darwin_arm64.tar.gz"},
		{Filename: "upmctl_0.1.3_linux_amd64.tar.gz"},
		{Filename: "upmctl_0.1.3_linux_arm64.tar.gz"},
		{Filename: "kubespray-upm-bootstrap_0.1.3_linux_amd64.tar.gz"},
	}
	got := releaseAssetFiles(entries)
	want := []string{
		checksumFile,
		"kubespray-upm-bootstrap_0.1.3_linux_amd64.tar.gz",
		releaseCandidateFile,
		"upmctl_0.1.3_darwin_arm64.tar.gz",
		"upmctl_0.1.3_linux_amd64.tar.gz",
		"upmctl_0.1.3_linux_arm64.tar.gz",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("releaseAssetFiles() = %v, want %v", got, want)
	}
}

func TestLoadReleaseCandidateProvenance(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, releaseCandidateFile)
	candidateID := "sha256:" + strings.Repeat("c", sha256.Size*2)
	contents := []byte(`{
  "apiVersion": "upmctl.release/v1alpha1",
  "kind": "ReleaseCandidate",
  "candidateId": "` + candidateID + `",
  "version": "0.1.3",
  "sourceCommit": "0123456789abcdef0123456789abcdef01234567"
}
`)
	if err := os.WriteFile(path, contents, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := loadReleaseCandidateProvenance(path, "0.1.3", "0123456789abcdef0123456789abcdef01234567")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(contents)
	if got.CandidateID != candidateID || got.ManifestSHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("candidate provenance = %#v", got)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("candidate-target.json", path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "candidate-target.json"), contents, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadReleaseCandidateProvenance(path, "0.1.3", "0123456789abcdef0123456789abcdef01234567"); err == nil || !strings.Contains(err.Error(), "regular non-symlink") {
		t.Fatalf("symlink candidate error = %v", err)
	}
}

func TestLoadReleaseCandidateProvenanceRejectsWrongBinding(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, releaseCandidateFile)
	const sourceCommit = "0123456789abcdef0123456789abcdef01234567"
	valid := `{"kind":"ReleaseCandidate","candidateId":"sha256:` + strings.Repeat("d", sha256.Size*2) + `","version":"0.1.3","sourceCommit":"` + sourceCommit + `"}`
	tests := []struct {
		name           string
		contents       string
		expectedCommit string
		wantError      string
	}{
		{name: "version", contents: strings.Replace(valid, `"version":"0.1.3"`, `"version":"0.1.2"`, 1), expectedCommit: sourceCommit, wantError: "version"},
		{name: "source commit", contents: valid, expectedCommit: strings.Repeat("f", 40), wantError: "sourceCommit"},
		{name: "candidate ID", contents: strings.Replace(valid, "sha256:"+strings.Repeat("d", sha256.Size*2), "sha256:short", 1), expectedCommit: sourceCommit, wantError: "candidateId"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(test.contents), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := loadReleaseCandidateProvenance(path, "0.1.3", test.expectedCommit); err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("wrong candidate binding error = %v, want %q", err, test.wantError)
			}
		})
	}
}

func TestReadDescriptionIncludesChecksums(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, checksumFile)
	if err := os.WriteFile(path, []byte("abc  package.tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	candidate := testCandidateProvenance()
	got, err := readDescription("", "0.1.0", "upmctl-v0.1.0", "abc123", "http://gitlab/pipeline/1", path, candidate)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# upmctl v0.1.0", "abc123", "upmctl-v0.1.0", "abc  package.tar.gz", candidate.CandidateID, candidate.ManifestSHA256} {
		if !strings.Contains(got, want) {
			t.Fatalf("description missing %q: %s", want, got)
		}
	}
}

func TestPublisherUploadsAndCreatesRelease(t *testing.T) {
	dir := t.TempDir()
	packageURL := "https://gitlab.example.test/api/v4/projects/42/packages/generic/upmctl/0.1.0"
	links := testManagedReleaseLinks("0.1.0", packageURL)
	assetBodies := make(map[string]string, len(links))
	for _, link := range links {
		assetBodies[link.Name] = "asset:" + link.Name
		if err := os.WriteFile(filepath.Join(dir, link.Name), []byte(assetBodies[link.Name]), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	uploaded := make(map[string]bool, len(links))
	uploadResponseClosed := make(map[string]*bool, len(links))
	created := false
	releaseGetCount := 0
	var createdRelease release
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get("JOB-TOKEN"); got != "secret" {
			t.Errorf("JOB-TOKEN = %q, want secret", got)
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/packages/") && r.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("Accept-Encoding = %q, want identity", r.Header.Get("Accept-Encoding"))
		}
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/packages/"):
			assetName := filepath.Base(r.URL.Path)
			body, ok := assetBodies[assetName]
			if !ok {
				t.Errorf("unexpected package lookup: %s", r.URL.Path)
			}
			if uploaded[assetName] {
				if closed := uploadResponseClosed[assetName]; closed == nil || !*closed {
					t.Errorf("upload response for %s was not closed before readback", assetName)
				}
				return testResponse(http.StatusOK, body), nil
			}
			return testResponse(http.StatusNotFound, ""), nil
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/packages/"):
			assetName := filepath.Base(r.URL.Path)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read upload: %v", err)
			}
			if string(body) != assetBodies[assetName] {
				t.Errorf("upload body for %s = %q, want %q", assetName, body, assetBodies[assetName])
			}
			uploaded[assetName] = true
			closed := false
			uploadResponseClosed[assetName] = &closed
			response := testResponse(http.StatusCreated, "")
			response.Body = closeTrackingBody{closed: &closed}
			return response, nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/releases/upmctl-v0.1.0"):
			releaseGetCount++
			if !created {
				return testResponse(http.StatusNotFound, ""), nil
			}
			body, err := json.Marshal(createdRelease)
			if err != nil {
				t.Errorf("encode created release: %v", err)
			}
			return testResponse(http.StatusOK, string(body)), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/releases"):
			var payload releaseRequest
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode release payload: %v", err)
			}
			if payload.TagName != "upmctl-v0.1.0" || payload.Assets == nil || len(payload.Assets.Links) != 6 {
				t.Errorf("unexpected release payload: %#v", payload)
			}
			if !strings.Contains(payload.Description, testCandidateProvenance().CandidateID) {
				t.Errorf("release description lacks candidate provenance: %q", payload.Description)
			}
			createdRelease = release{
				Name: payload.Name, TagName: payload.TagName, Description: payload.Description,
				Assets: *payload.Assets,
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
		packageURL: packageURL,
	}
	for _, link := range links {
		if err := p.ensurePackage(filepath.Join(dir, link.Name), link.Name); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.reconcileRelease("upmctl-v0.1.0", "0.1.0", "generated", links, testCandidateProvenance()); err != nil {
		t.Fatal(err)
	}
	if len(uploaded) != 6 || !uploaded[releaseCandidateFile] || !created || releaseGetCount != 2 {
		t.Fatalf("uploaded=%v created=%v releaseGETs=%d, want all six assets, release, and postcondition GET", uploaded, created, releaseGetCount)
	}
}

func TestPublisherRejectsIncompleteCreatedReleasePostcondition(t *testing.T) {
	const tag = "upmctl-v0.1.0"
	links := testManagedReleaseLinks("0.1.0", "https://gitlab.example.test/packages")
	getCount := 0
	var created release
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/releases/"+tag):
			getCount++
			if getCount == 1 {
				return testResponse(http.StatusNotFound, ""), nil
			}
			// Simulate an API that accepted the POST but failed to persist the
			// managed links. The publisher must detect this on readback.
			created.Assets.Links = nil
			body, err := json.Marshal(created)
			if err != nil {
				t.Errorf("encode created release: %v", err)
			}
			return testResponse(http.StatusOK, string(body)), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/releases"):
			var payload releaseRequest
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode release payload: %v", err)
			}
			created = release{
				Name: payload.Name, TagName: payload.TagName, Description: payload.Description,
				Assets: *payload.Assets,
			}
			return testResponse(http.StatusCreated, ""), nil
		default:
			return testResponse(http.StatusNotFound, ""), nil
		}
	})}
	p := &publisher{
		apiBase:   "https://gitlab.example.test/api/v4",
		projectID: "42",
		token:     "secret",
		client:    client,
	}
	err := p.reconcileRelease(tag, "0.1.0", "generated", links, testCandidateProvenance())
	if err == nil || !strings.Contains(err.Error(), "postcondition") {
		t.Fatalf("incomplete created release error = %v, want postcondition failure", err)
	}
	if getCount != 2 {
		t.Fatalf("release GET count = %d, want 2", getCount)
	}
}

func TestPublisherRejectsCorruptPostUploadBytes(t *testing.T) {
	dir := t.TempDir()
	assetName := releaseCandidateFile
	assetPath := filepath.Join(dir, assetName)
	if err := os.WriteFile(assetPath, []byte("expected"), 0o644); err != nil {
		t.Fatal(err)
	}
	getCount := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.Method {
		case http.MethodGet:
			getCount++
			if getCount == 1 {
				return testResponse(http.StatusNotFound, ""), nil
			}
			return testResponse(http.StatusOK, "corrupt"), nil
		case http.MethodPut:
			return testResponse(http.StatusCreated, ""), nil
		default:
			return testResponse(http.StatusMethodNotAllowed, ""), nil
		}
	})}
	p := &publisher{token: "secret", client: client, packageURL: "https://gitlab.example.test/packages"}
	err := p.ensurePackage(assetPath, assetName)
	if err == nil || !strings.Contains(err.Error(), "uploaded package checksum mismatch") {
		t.Fatalf("corrupt post-upload package error = %v", err)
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

func TestReconcileExistingReleasePreservesUnknownLinksAndIsIdempotent(t *testing.T) {
	const version = "0.1.2"
	packageURL := "https://example.test/0.1.2"
	desired := testManagedReleaseLinks(version, packageURL)
	candidate := testCandidateProvenance()
	current := release{
		Name:        "existing",
		TagName:     "upmctl-v0.1.2",
		Description: "signed notes",
		Assets: releaseAssets{Links: []assetLink{
			{ID: 1, Name: "README", URL: "https://example.test/readme", LinkType: "other"},
			{ID: 2, Name: "release-advisory", URL: "https://example.test/advisory", LinkType: "other"},
			{ID: 3, Name: desired[0].Name, URL: desired[0].URL, LinkType: desired[0].LinkType},
		}},
	}
	getCount := 0
	createCount := 0
	putCount := 0
	nextID := 10
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/releases/upmctl-v0.1.2"):
			getCount++
			body, err := json.Marshal(current)
			if err != nil {
				t.Fatalf("encode release: %v", err)
			}
			return testResponse(http.StatusOK, string(body)), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/assets/links"):
			var link assetLink
			if err := json.NewDecoder(r.Body).Decode(&link); err != nil {
				t.Fatalf("decode link create: %v", err)
			}
			link.ID = nextID
			nextID++
			createCount++
			current.Assets.Links = append(current.Assets.Links, link)
			return testResponse(http.StatusCreated, ""), nil
		case r.Method == http.MethodDelete:
			t.Fatalf("reconciliation must not delete release links: %s", r.URL.Path)
			return testResponse(http.StatusMethodNotAllowed, ""), nil
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/releases/upmctl-v0.1.2"):
			var update releaseRequest
			if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
				t.Fatalf("decode update: %v", err)
			}
			if update.Assets != nil {
				t.Fatalf("release update must not send assets.links: %#v", update.Assets.Links)
			}
			current.Name = update.Name
			current.Description = update.Description
			putCount++
			return testResponse(http.StatusOK, ""), nil
		default:
			return testResponse(http.StatusMethodNotAllowed, ""), nil
		}
	})}
	p := &publisher{apiBase: "https://gitlab.example.test/api/v4", projectID: "42", token: "secret", client: client}
	for run := 1; run <= 2; run++ {
		if err := p.reconcileRelease("upmctl-v0.1.2", version, "generated", desired, candidate); err != nil {
			t.Fatalf("reconcile run %d: %v", run, err)
		}
	}
	if current.Name != "existing" || !strings.Contains(current.Description, "signed notes") {
		t.Fatalf("existing release metadata was not preserved: %#v", current)
	}
	if count := strings.Count(current.Description, candidateProvenanceStart); count != 1 {
		t.Fatalf("candidate provenance blocks = %d, want 1: %s", count, current.Description)
	}
	for _, name := range []string{"README", "release-advisory"} {
		found := false
		for _, link := range current.Assets.Links {
			found = found || link.Name == name
		}
		if !found {
			t.Fatalf("unknown link %q was not preserved: %#v", name, current.Assets.Links)
		}
	}
	if createCount != 5 {
		t.Fatalf("created links = %d, want five missing managed links exactly once", createCount)
	}
	if putCount != 2 || getCount != 4 {
		t.Fatalf("PUT=%d GET=%d, want two idempotent reconciliations", putCount, getCount)
	}
}

func TestReconcileExistingReleaseRejectsManagedLinkConflict(t *testing.T) {
	const version = "0.1.3"
	desired := testManagedReleaseLinks(version, "https://example.test/0.1.3")
	existing := release{
		Name:        "existing",
		TagName:     "upmctl-v0.1.3",
		Description: "signed notes",
		Assets: releaseAssets{Links: []assetLink{{
			ID: 7, Name: releaseCandidateFile, URL: "https://attacker.invalid/release-candidate.json", LinkType: "other",
		}}},
	}
	mutated := false
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			body, err := json.Marshal(existing)
			if err != nil {
				t.Fatal(err)
			}
			return testResponse(http.StatusOK, string(body)), nil
		}
		mutated = true
		return testResponse(http.StatusMethodNotAllowed, ""), nil
	})}
	p := &publisher{apiBase: "https://gitlab.example.test/api/v4", projectID: "42", token: "secret", client: client}
	err := p.reconcileRelease("upmctl-v0.1.3", version, "generated", desired, testCandidateProvenance())
	if err == nil || !strings.Contains(err.Error(), "managed release link conflict") {
		t.Fatalf("managed link conflict error = %v", err)
	}
	if mutated {
		t.Fatal("managed link conflict mutated the release")
	}
}

func TestPublisherReusesOnlyMatchingPackage(t *testing.T) {
	dir := t.TempDir()
	assetName := releaseCandidateFile
	assetPath := filepath.Join(dir, assetName)
	if err := os.WriteFile(assetPath, []byte("matching"), 0o644); err != nil {
		t.Fatal(err)
	}
	remote := []byte("matching")
	mutated := false
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			mutated = true
			return testResponse(http.StatusMethodNotAllowed, ""), nil
		}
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
	if mutated {
		t.Fatal("existing candidate package mismatch attempted an upload")
	}
}

func TestPublisherRejectsSymlinkedCandidateManifest(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "candidate-target.json")
	if err := os.WriteFile(target, []byte("candidate"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, releaseCandidateFile)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	p := &publisher{token: "secret", client: &http.Client{}, packageURL: "https://gitlab.example.test/packages"}
	if err := p.ensurePackage(path, releaseCandidateFile); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("symlink candidate error = %v", err)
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
	candidate := testCandidateProvenance()
	got, err := readDescription(notes, "0.1.1", "upmctl-v0.1.1", "def456", "http://gitlab/pipeline/2", checksums, candidate)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Release notes", "Fixed release gating.", "## Build provenance", "def456", "abc  package.tar.gz", candidate.CandidateID, candidate.ManifestSHA256} {
		if !strings.Contains(got, want) {
			t.Fatalf("description missing %q: %s", want, got)
		}
	}
}

func TestMergeCandidateProvenanceIsIdempotentAndRejectsConflict(t *testing.T) {
	candidate := testCandidateProvenance()
	once, err := mergeCandidateProvenance("signed notes", candidate)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := mergeCandidateProvenance(once, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if once != twice || strings.Count(twice, candidateProvenanceStart) != 1 {
		t.Fatalf("candidate provenance is not idempotent:\n%s", twice)
	}
	other := candidate
	other.ManifestSHA256 = strings.Repeat("e", sha256.Size*2)
	if _, err := mergeCandidateProvenance(once, other); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("conflicting candidate provenance error = %v", err)
	}
}
