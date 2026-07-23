//go:build darwin

package envlock

import (
	"fmt"
	"strings"
	"syscall"
)

func requireLocalFilesystem(path string) error {
	var state syscall.Statfs_t
	if err := syscall.Statfs(path, &state); err != nil {
		return fmt.Errorf("%w: inspect workspace filesystem: %v", ErrUnsafe, err)
	}
	bytes := make([]byte, 0, len(state.Fstypename))
	for _, value := range state.Fstypename {
		if value == 0 {
			break
		}
		bytes = append(bytes, byte(value))
	}
	typeName := strings.ToLower(string(bytes))
	if !supportedDarwinFilesystemType(typeName) {
		return fmt.Errorf("%w: filesystem %q does not provide supported local lock semantics", ErrUnsafe, typeName)
	}
	return nil
}

// supportedDarwinFilesystemType is deliberately an allowlist. APFS is the
// production macOS workspace filesystem; HFS is retained for supported local
// volumes. Unknown, network, userspace and synthetic filesystems fail closed.
func supportedDarwinFilesystemType(value string) bool {
	switch strings.ToLower(value) {
	case "apfs", "hfs":
		return true
	default:
		return false
	}
}
