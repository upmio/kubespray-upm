// Command gitlabrelease publishes the release-candidate packages produced by
// this repository to GitLab's Generic Package Registry and creates (or
// reconciles) the matching GitLab Release. It deliberately uses CI_JOB_TOKEN
// so no long-lived personal token is needed in CI.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	productName   = "upmctl"
	checksumFile  = "SHA256SUMS"
	packageFormat = "upmctl"
)

type assetLink struct {
	ID       int    `json:"id,omitempty"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	LinkType string `json:"link_type,omitempty"`
}

type releaseAssets struct {
	Links []assetLink `json:"links"`
}

type release struct {
	Name        string        `json:"name"`
	TagName     string        `json:"tag_name"`
	Description string        `json:"description"`
	Assets      releaseAssets `json:"assets"`
}

type releaseRequest struct {
	Name        string         `json:"name,omitempty"`
	TagName     string         `json:"tag_name,omitempty"`
	Ref         string         `json:"ref,omitempty"`
	Description string         `json:"description,omitempty"`
	Assets      *releaseAssets `json:"assets,omitempty"`
}

type publisher struct {
	apiBase    string
	projectID  string
	token      string
	client     *http.Client
	packageURL string
}

type checksumEntry struct {
	Digest   string
	Filename string
}

func main() {
	var dist, version, tag, commit, pipelineURL, descriptionFile string
	flag.StringVar(&dist, "dist", "", "release-candidate directory containing archives and SHA256SUMS")
	flag.StringVar(&version, "version", "", "release version without the upmctl-v prefix")
	flag.StringVar(&tag, "tag", "", "Git tag to release")
	flag.StringVar(&commit, "commit", "", "source commit SHA")
	flag.StringVar(&pipelineURL, "pipeline-url", "", "CI pipeline URL")
	flag.StringVar(&descriptionFile, "description-file", "", "optional Markdown release description")
	flag.Parse()

	if flag.NArg() != 0 || dist == "" || version == "" || tag == "" || commit == "" {
		fatalf("usage: gitlabrelease -dist DIR -version VERSION -tag TAG -commit SHA [-pipeline-url URL] [-description-file FILE]")
	}
	if !strings.HasPrefix(tag, "upmctl-v") || strings.TrimPrefix(tag, "upmctl-v") != version {
		fatalf("tag must be upmctl-v<version> and match -version")
	}
	if strings.ContainsAny(version, "/\\") || strings.HasPrefix(version, ".") || strings.HasSuffix(version, ".") {
		fatalf("invalid release version: %s", version)
	}
	apiBase := strings.TrimRight(os.Getenv("CI_API_V4_URL"), "/")
	projectID := os.Getenv("CI_PROJECT_ID")
	token := os.Getenv("CI_JOB_TOKEN")
	if apiBase == "" || projectID == "" || token == "" {
		fatalf("CI_API_V4_URL, CI_PROJECT_ID and CI_JOB_TOKEN are required")
	}

	dist, err := filepath.Abs(dist)
	if err != nil {
		fatalf("resolve dist: %v", err)
	}
	entries, err := loadChecksums(filepath.Join(dist, checksumFile))
	if err != nil {
		fatalf("load checksums: %v", err)
	}
	if err := validateReleaseEntries(entries, version); err != nil {
		fatalf("validate release assets: %v", err)
	}
	if err := verifyChecksums(dist, entries); err != nil {
		fatalf("verify release checksums: %v", err)
	}

	files := make([]string, 0, len(entries)+1)
	files = append(files, checksumFile)
	for _, entry := range entries {
		files = append(files, entry.Filename)
	}
	sort.Strings(files)

	p := &publisher{
		apiBase:    apiBase,
		projectID:  projectID,
		token:      token,
		client:     releaseHTTPClient(),
		packageURL: fmt.Sprintf("%s/projects/%s/packages/generic/%s/%s", apiBase, url.PathEscape(projectID), packageFormat, url.PathEscape(version)),
	}
	links := make([]assetLink, 0, len(files))
	for _, filename := range files {
		path := filepath.Join(dist, filename)
		if err := p.ensurePackage(path, filename); err != nil {
			fatalf("publish %s: %v", filename, err)
		}
		links = append(links, assetLink{
			Name: filename, URL: p.packageURL + "/" + url.PathEscape(filename), LinkType: "package",
		})
	}

	description, err := readDescription(descriptionFile, version, tag, commit, pipelineURL, filepath.Join(dist, checksumFile))
	if err != nil {
		fatalf("read release description: %v", err)
	}
	if err := p.reconcileRelease(tag, version, description, links); err != nil {
		fatalf("reconcile GitLab Release: %v", err)
	}
	fmt.Printf("GitLab Release %s published with %d package assets\n", tag, len(links))
}

func releaseHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 2 * time.Minute,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func validateReleaseEntries(entries []checksumEntry, version string) error {
	expected := map[string]struct{}{
		fmt.Sprintf("upmctl_%s_darwin_arm64.tar.gz", version):                 {},
		fmt.Sprintf("upmctl_%s_linux_amd64.tar.gz", version):                  {},
		fmt.Sprintf("upmctl_%s_linux_arm64.tar.gz", version):                  {},
		fmt.Sprintf("kubespray-upm-bootstrap_%s_linux_amd64.tar.gz", version): {},
	}
	if len(entries) != len(expected) {
		return fmt.Errorf("expected exactly %d release archives, found %d", len(expected), len(entries))
	}
	for _, entry := range entries {
		if _, ok := expected[entry.Filename]; !ok {
			return fmt.Errorf("unexpected release archive %q", entry.Filename)
		}
		delete(expected, entry.Filename)
	}
	if len(expected) != 0 {
		missing := make([]string, 0, len(expected))
		for filename := range expected {
			missing = append(missing, filename)
		}
		sort.Strings(missing)
		return fmt.Errorf("missing release archives: %s", strings.Join(missing, ", "))
	}
	return nil
}

func (p *publisher) ensurePackage(path, filename string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("release asset is not a regular file: %s", filename)
	}
	assetURL := p.packageURL + "/" + url.PathEscape(filename)
	remoteDigest, found, err := p.packageDigest(assetURL)
	if err != nil {
		return err
	}
	if found {
		localDigest, err := fileDigest(path)
		if err != nil {
			return err
		}
		if localDigest != remoteDigest {
			return fmt.Errorf("existing package checksum mismatch for %s: local %s, remote %s", filename, localDigest, remoteDigest)
		}
		return nil
	}

	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	req, err := http.NewRequest(http.MethodPut, assetURL, file)
	if err != nil {
		return err
	}
	req.Header.Set("JOB-TOKEN", p.token)
	req.Header.Set("Content-Type", "application/octet-stream")
	fileInfo, err := file.Stat()
	if err != nil {
		return err
	}
	req.ContentLength = fileInfo.Size()
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("upload package: HTTP %d: %s", resp.StatusCode, responseSnippet(resp.Body))
	}
	return nil
}

func (p *publisher) packageDigest(assetURL string) (string, bool, error) {
	req, err := p.newRequest(http.MethodGet, assetURL, nil, "")
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := p.client.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, fmt.Errorf("check package URL: HTTP %d: %s", resp.StatusCode, responseSnippet(resp.Body))
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, resp.Body); err != nil {
		return "", false, err
	}
	return hex.EncodeToString(hash.Sum(nil)), true, nil
}

func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (p *publisher) reconcileRelease(tag, version, generatedDescription string, links []assetLink) error {
	existing, found, err := p.getRelease(tag)
	if err != nil {
		return err
	}
	if !found {
		payload := releaseRequest{
			Name:        productName + " v" + version,
			TagName:     tag,
			Ref:         tag,
			Description: generatedDescription,
			Assets:      &releaseAssets{Links: links},
		}
		return p.sendRelease(http.MethodPost, p.releasesURL(), payload, http.StatusCreated, http.StatusOK)
	}

	matched := make(map[string]struct{}, len(links))
	desiredByName := make(map[string]assetLink, len(links))
	for _, link := range links {
		desiredByName[link.Name] = link
	}
	for _, current := range existing.Assets.Links {
		desired, ok := desiredByName[current.Name]
		if ok && sameReleaseLink(current, desired) {
			matched[current.Name] = struct{}{}
			continue
		}
		if current.ID <= 0 {
			return fmt.Errorf("existing release link %q has no valid ID", current.Name)
		}
		if err := p.deleteReleaseLink(tag, current.ID); err != nil {
			return fmt.Errorf("delete release link %q: %w", current.Name, err)
		}
	}
	for _, desired := range links {
		if _, ok := matched[desired.Name]; ok {
			continue
		}
		if err := p.createReleaseLink(tag, desired); err != nil {
			return fmt.Errorf("create release link %q: %w", desired.Name, err)
		}
	}

	name := existing.Name
	if name == "" {
		name = productName + " v" + version
	}
	description := existing.Description
	if description == "" {
		description = generatedDescription
	}
	payload := releaseRequest{Name: name, Description: description}
	if err := p.sendRelease(http.MethodPut, p.releaseURL(tag), payload, http.StatusOK); err != nil {
		return err
	}
	updated, found, err := p.getRelease(tag)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("release disappeared during link verification")
	}
	if !sameReleaseLinks(updated.Assets.Links, links) {
		return fmt.Errorf("release link postcondition failed: found %d links, expected %d", len(updated.Assets.Links), len(links))
	}
	return nil
}

func sameReleaseLink(current, desired assetLink) bool {
	return current.Name == desired.Name && current.URL == desired.URL && current.LinkType == desired.LinkType
}

func sameReleaseLinks(current, desired []assetLink) bool {
	if len(current) != len(desired) {
		return false
	}
	byName := make(map[string]assetLink, len(current))
	for _, link := range current {
		if _, duplicate := byName[link.Name]; duplicate {
			return false
		}
		byName[link.Name] = link
	}
	for _, link := range desired {
		actual, ok := byName[link.Name]
		if !ok || !sameReleaseLink(actual, link) {
			return false
		}
	}
	return true
}

func (p *publisher) createReleaseLink(tag string, link assetLink) error {
	link.ID = 0
	body, err := json.Marshal(link)
	if err != nil {
		return err
	}
	req, err := p.newRequest(http.MethodPost, p.releaseLinksURL(tag), strings.NewReader(string(body)), "application/json")
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitLab Release Links API: HTTP %d: %s", resp.StatusCode, responseSnippet(resp.Body))
	}
	return nil
}

func (p *publisher) deleteReleaseLink(tag string, linkID int) error {
	req, err := p.newRequest(http.MethodDelete, p.releaseLinkURL(tag, linkID), nil, "")
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("GitLab Release Links API: HTTP %d: %s", resp.StatusCode, responseSnippet(resp.Body))
	}
	return nil
}

func (p *publisher) getRelease(tag string) (release, bool, error) {
	req, err := p.newRequest(http.MethodGet, p.releaseURL(tag), nil, "")
	if err != nil {
		return release{}, false, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return release{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return release{}, false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return release{}, false, fmt.Errorf("get release: HTTP %d: %s", resp.StatusCode, responseSnippet(resp.Body))
	}
	var value release
	if err := json.NewDecoder(resp.Body).Decode(&value); err != nil {
		return release{}, false, err
	}
	return value, true, nil
}

func (p *publisher) sendRelease(method, endpoint string, payload releaseRequest, accepted ...int) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := p.newRequest(method, endpoint, strings.NewReader(string(body)), "application/json")
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	for _, code := range accepted {
		if resp.StatusCode == code {
			return nil
		}
	}
	return fmt.Errorf("GitLab Release API: HTTP %d: %s", resp.StatusCode, responseSnippet(resp.Body))
}

func (p *publisher) newRequest(method, endpoint string, body io.Reader, contentType string) (*http.Request, error) {
	req, err := http.NewRequest(method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("JOB-TOKEN", p.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req, nil
}

func (p *publisher) releaseURL(tag string) string {
	return p.releasesURL() + "/" + url.PathEscape(tag)
}

func (p *publisher) releaseLinksURL(tag string) string {
	return p.releaseURL(tag) + "/assets/links"
}

func (p *publisher) releaseLinkURL(tag string, linkID int) string {
	return p.releaseLinksURL(tag) + "/" + strconv.Itoa(linkID)
}

func (p *publisher) releasesURL() string {
	return fmt.Sprintf("%s/projects/%s/releases", p.apiBase, url.PathEscape(p.projectID))
}

func loadChecksums(path string) ([]checksumEntry, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	var entries []checksumEntry
	seen := make(map[string]struct{})
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || len(fields[0]) != sha256.Size*2 {
			return nil, fmt.Errorf("invalid checksum line %q", line)
		}
		if _, err := hex.DecodeString(fields[0]); err != nil {
			return nil, fmt.Errorf("invalid checksum digest for %s: %w", fields[1], err)
		}
		filename := strings.TrimPrefix(fields[1], "*")
		if filename == "" || filepath.Base(filename) != filename || filename == checksumFile {
			return nil, fmt.Errorf("invalid checksum filename %q", fields[1])
		}
		if _, ok := seen[filename]; ok {
			return nil, fmt.Errorf("duplicate checksum filename %q", filename)
		}
		seen[filename] = struct{}{}
		entries = append(entries, checksumEntry{Digest: strings.ToLower(fields[0]), Filename: filename})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, errors.New("checksum file is empty")
	}
	return entries, nil
}

func verifyChecksums(dist string, entries []checksumEntry) error {
	for _, entry := range entries {
		path := filepath.Join(dist, entry.Filename)
		file, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("open %s: %w", entry.Filename, err)
		}
		hash := sha256.New()
		_, copyErr := io.Copy(hash, file)
		closeErr := file.Close()
		if copyErr != nil {
			return fmt.Errorf("hash %s: %w", entry.Filename, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close %s: %w", entry.Filename, closeErr)
		}
		actual := hex.EncodeToString(hash.Sum(nil))
		if actual != entry.Digest {
			return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", entry.Filename, entry.Digest, actual)
		}
	}
	return nil
}

func readDescription(path, version, tag, commit, pipelineURL, checksumsPath string) (string, error) {
	var notes []byte
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		notes = data
	}
	data, err := os.ReadFile(checksumsPath)
	if err != nil {
		return "", err
	}
	var builder strings.Builder
	if len(notes) > 0 {
		builder.Write(notes)
		if notes[len(notes)-1] != '\n' {
			builder.WriteByte('\n')
		}
		builder.WriteByte('\n')
	} else {
		fmt.Fprintf(&builder, "# %s v%s\n\n", productName, version)
	}
	builder.WriteString("## Build provenance\n\n")
	fmt.Fprintf(&builder, "Built from commit `%s`.\n\n", commit)
	if pipelineURL != "" {
		fmt.Fprintf(&builder, "CI pipeline: %s\n\n", pipelineURL)
	}
	fmt.Fprintf(&builder, "Tag: `%s`\n\n", tag)
	builder.WriteString("## Release assets\n\nSHA-256 checksums:\n\n```text\n")
	builder.Write(data)
	if len(data) == 0 || data[len(data)-1] != '\n' {
		builder.WriteByte('\n')
	}
	builder.WriteString("```\n")
	return builder.String(), nil
}

func responseSnippet(reader io.Reader) string {
	data, _ := io.ReadAll(io.LimitReader(reader, 2048))
	return strings.TrimSpace(string(data))
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "gitlabrelease: "+format+"\n", args...)
	os.Exit(2)
}
