//go:build linux

package envlock

import "testing"

func TestLinuxFilesystemAllowlistFailsClosed(t *testing.T) {
	for _, value := range []int64{0x0000EF53, 0x58465342, 0x9123683E} {
		if !supportedLinuxFilesystemType(value) {
			t.Fatalf("local filesystem %#x was rejected", value)
		}
	}
	for _, value := range []int64{
		0, 0x00006969, 0xFF534D42, 0x0000517B, 0x65735546,
		0x00C36400, 0x01021997, 0x00007375, 0x0000564C,
		0x01021994, // tmpfs is not durable across restart
		0x794C7630, // overlayfs hides the backing filesystem identity
	} {
		if supportedLinuxFilesystemType(value) {
			t.Fatalf("unproven filesystem %#x was accepted", value)
		}
	}
}
