//go:build upmctl_test

package approval

// TestAutoApprovalBuildEnabled is true only for an explicitly tagged test
// candidate. Release builds must not expose automatic approval.
const TestAutoApprovalBuildEnabled = true
