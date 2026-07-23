//go:build darwin

package envlock

import "testing"

func TestDarwinFilesystemAllowlistFailsClosed(t *testing.T) {
	for _, value := range []string{"apfs", "APFS", "hfs"} {
		if !supportedDarwinFilesystemType(value) {
			t.Fatalf("local filesystem %q was rejected", value)
		}
	}
	for _, value := range []string{"", "unknown", "nfs", "smbfs", "afpfs", "webdav", "osxfuse", "macfuse", "fusefs", "devfs"} {
		if supportedDarwinFilesystemType(value) {
			t.Fatalf("unproven filesystem %q was accepted", value)
		}
	}
}
