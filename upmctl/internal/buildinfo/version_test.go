package buildinfo

import "testing"

func TestDefaultVersionIsReleaseNeutral(t *testing.T) {
	if Version != "dev" {
		t.Fatalf("Version = %q, want release-neutral dev default", Version)
	}
}

func TestCurrentUsesInjectedBuildMetadata(t *testing.T) {
	oldVersion, oldCommit, oldDate := Version, GitCommit, BuildDate
	t.Cleanup(func() {
		Version, GitCommit, BuildDate = oldVersion, oldCommit, oldDate
	})

	Version = "1.2.3"
	GitCommit = "0123456789abcdef"
	BuildDate = "2026-08-25T00:00:00Z"

	got := Current()
	if got.Version != Version || got.GitCommit != GitCommit || got.BuildDate != BuildDate {
		t.Fatalf("Current() metadata = %#v", got)
	}
	if got.APIVersion != APIVersion || got.GoVersion == "" || got.Platform == "" {
		t.Fatalf("Current() runtime metadata = %#v", got)
	}
}
