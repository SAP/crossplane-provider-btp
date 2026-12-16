package resources

import (
	"strings"
	"testing"

	"github.com/SAP/xp-clifford/parsan"
	"github.com/stretchr/testify/require"
)

func TestDisambiguateK8sResourceNames(t *testing.T) {
	t.Parallel()

	names := map[string]string{
		"sa-one/Admin": "admin.sa-one",
		"sa-one/admin": "admin.sa-one",
		"sa-one/beta":  "beta.sa-one",
		"sa-one/":      UndefinedName,
		"sa-two/":      UndefinedName,
	}

	resolved, renamed := DisambiguateK8sResourceNames(names)

	require.Equal(t, map[string]bool{"sa-one/Admin": true, "sa-one/admin": true}, renamed)
	require.Equal(t, "beta.sa-one", resolved["sa-one/beta"])
	require.Equal(t, UndefinedName, resolved["sa-one/"])
	require.Equal(t, UndefinedName, resolved["sa-two/"])

	require.NotEqual(t, resolved["sa-one/Admin"], resolved["sa-one/admin"])
	for _, id := range []string{"sa-one/Admin", "sa-one/admin"} {
		require.True(t, strings.HasPrefix(resolved[id], "admin.sa-one.h"), resolved[id])
		requireValidK8sName(t, resolved[id])
	}

	again, _ := DisambiguateK8sResourceNames(names)
	require.Equal(t, resolved, again, "result must be deterministic")
}

func TestDisambiguateK8sResourceNames_MaxLength(t *testing.T) {
	t.Parallel()

	// Four valid 63-character labels, cut to the maximum length.
	label := strings.Repeat("a", 61) + "-b"
	long := strings.Join([]string{label, label, label, label}, ".")[:k8sResourceNameMaxLen]
	requireValidK8sName(t, long)

	resolved, renamed := DisambiguateK8sResourceNames(map[string]string{"a": long, "b": long})

	require.Len(t, renamed, 2)
	require.NotEqual(t, resolved["a"], resolved["b"])
	for _, name := range resolved {
		require.LessOrEqual(t, len(name), k8sResourceNameMaxLen)
		requireValidK8sName(t, name)
	}

	// The cut at 253-10 characters lands right after a '.', which must be
	// stripped so no empty label is produced.
	cut := strings.Repeat(strings.Repeat("a", 26)+".", 9) + "bbbbbbbbbb"
	requireValidK8sName(t, cut)
	resolved, _ = DisambiguateK8sResourceNames(map[string]string{"a": cut, "b": cut})
	for _, name := range resolved {
		require.NotContains(t, name, "..")
		requireValidK8sName(t, name)
	}
}

func requireValidK8sName(t *testing.T, name string) {
	t.Helper()
	require.Equal(t, []string{name}, parsan.ParseAndSanitize(name, parsan.RFC1035LowerSubdomain),
		"%q must already be a valid resource name", name)
}
