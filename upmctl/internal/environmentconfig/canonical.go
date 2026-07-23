package environmentconfig

import (
	"crypto/sha256"
	"encoding/hex"

	upmdigest "github.com/upmio/kubespray-upm/upmctl/internal/digest"
)

// CanonicalJSON validates and normalizes value, then returns its compact,
// deterministic JSON representation. Object keys are lexicographically sorted;
// array order is deliberately preserved because it can carry configuration
// meaning (for example DNS server priority).
func CanonicalJSON(value EnvironmentConfig) ([]byte, error) {
	normalized, err := Normalize(value)
	if err != nil {
		return nil, err
	}
	return upmdigest.CanonicalJSON(normalized)
}

// ConfigDigest returns sha256:<lowercase-hex> over CanonicalJSON(value).
// It never hashes source bytes, so JSON whitespace and object member order do
// not affect the result.
func ConfigDigest(value EnvironmentConfig) (string, error) {
	canonical, err := CanonicalJSON(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// CanonicalJSON is the method form of CanonicalJSON.
func (value EnvironmentConfig) CanonicalJSON() ([]byte, error) {
	return CanonicalJSON(value)
}

// Digest is the method form of ConfigDigest.
func (value EnvironmentConfig) Digest() (string, error) {
	return ConfigDigest(value)
}
