package resources

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const (
	k8sResourceNameMaxLen = 253
	k8sNameHashLen        = 8
)

// DisambiguateK8sResourceNames resolves Kubernetes resource name collisions.
// Sanitizing lowercases names and replaces invalid characters, so distinct
// resources (e.g. role collections "Admin" and "admin" in the same subaccount)
// can generate the same name. The input maps resource ID to generated name. Every
// colliding resource gets a short hash of its ID appended, so the result is
// deterministic and independent of iteration order. It returns the resolved
// names by ID and the set of IDs whose name was changed. UndefinedName is never
// changed, since those resources already carry a warning.
func DisambiguateK8sResourceNames(names map[string]string) (map[string]string, map[string]bool) {
	counts := make(map[string]int, len(names))
	for _, name := range names {
		counts[name]++
	}

	resolved := make(map[string]string, len(names))
	renamed := make(map[string]bool)
	for id, name := range names {
		if counts[name] < 2 || name == UndefinedName {
			resolved[id] = name
			continue
		}
		resolved[id] = withHashSuffix(name, id)
		renamed[id] = true
	}
	return resolved, renamed
}

// withHashSuffix appends the hash as its own DNS label so that the existing
// labels keep their length; only the total length has to be checked.
func withHashSuffix(name, id string) string {
	sum := sha256.Sum256([]byte(id))
	// A label must start with a letter, the hex digest may start with a digit.
	suffix := ".h" + hex.EncodeToString(sum[:])[:k8sNameHashLen]

	if maxLen := k8sResourceNameMaxLen - len(suffix); len(name) > maxLen {
		name = strings.TrimRight(name[:maxLen], ".-")
	}
	return name + suffix
}
