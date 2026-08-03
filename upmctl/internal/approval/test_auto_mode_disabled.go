//go:build !upmctl_test

package approval

// TestAutoApprovalBuildEnabled is false in normal/release builds. The
// non-interactive approval path is only compiled into an explicitly tagged
// test candidate.
const TestAutoApprovalBuildEnabled = false
