//go:build linux

package envlock

import (
	"fmt"
	"syscall"
)

func requireLocalFilesystem(path string) error {
	var state syscall.Statfs_t
	if err := syscall.Statfs(path, &state); err != nil {
		return fmt.Errorf("%w: inspect workspace filesystem: %v", ErrUnsafe, err)
	}
	if !supportedLinuxFilesystemType(int64(state.Type)) {
		return fmt.Errorf("%w: filesystem type %#x does not provide supported local lock semantics", ErrUnsafe, state.Type)
	}
	return nil
}

// supportedLinuxFilesystemType is deliberately an allowlist. Unknown,
// pseudo, network, distributed, userspace and overlay filesystems fail closed
// because upmctl cannot prove that flock plus the durable fencing-token
// protocol has the required host-local persistence semantics on them.
func supportedLinuxFilesystemType(value int64) bool {
	switch value {
	case 0x0000EF53, // ext2/ext3/ext4
		0x58465342, // XFS
		0x9123683E: // Btrfs
		return true
	default:
		return false
	}
}
