package btpcli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	stdoutMarker = "SYNTHETIC-STDOUT-CLIENTSECRET-4f1c"
	stderrMarker = "SYNTHETIC-STDERR-PRIVATEKEY-9a7e"
)

// TestListSubaccountApiCredentialsOmitsOutputOnFailure verifies that credential
// material printed by the btp CLI never ends up in the returned error, neither
// when the CLI exits unsuccessfully nor when its output cannot be decoded.
func TestListSubaccountApiCredentialsOmitsOutputOnFailure(t *testing.T) {
	for _, tt := range []struct {
		name         string
		script       string
		wantExitCode int
		wantMessage  string
	}{
		{
			name:         "non-zero exit after emitting markers",
			script:       "echo '{\"clientsecret\":\"" + stdoutMarker + "\"}'\necho 'key=" + stderrMarker + "' >&2\nexit 3\n",
			wantExitCode: 3,
			wantMessage:  "btp CLI list security/api-credential for subaccount sa-1 exited with code 3 (output omitted)",
		},
		{
			name:         "undecodable output",
			script:       "echo 'clientsecret=" + stdoutMarker + "'\necho 'key=" + stderrMarker + "' >&2\n",
			wantExitCode: -1,
			wantMessage:  "btp CLI list security/api-credential for subaccount sa-1 returned an unexpected response format (output omitted)",
		},
		{
			name:         "wrong JSON type",
			script:       "echo '{\"clientsecret\":\"" + stdoutMarker + "\"}'\n",
			wantExitCode: -1,
			wantMessage:  "btp CLI list security/api-credential for subaccount sa-1 returned an unexpected response format (output omitted)",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := NewClient(writeFakeCLI(t, tt.script))

			credentials, err := client.ListSubaccountApiCredentials(t.Context(), "sa-1")
			require.Error(t, err)
			require.Nil(t, credentials)
			require.EqualError(t, err, tt.wantMessage)
			assertNoMarkers(t, err)

			var cmdErr *SensitiveCommandError
			require.ErrorAs(t, err, &cmdErr)
			require.Equal(t, "list security/api-credential", cmdErr.Operation)
			require.Equal(t, "sa-1", cmdErr.SubaccountID)
			require.Equal(t, tt.wantExitCode, cmdErr.ExitCode)

			// The wrapped exit error must not retain the captured stderr either.
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				require.Equal(t, tt.wantExitCode, exitErr.ExitCode())
				require.Empty(t, exitErr.Stderr)
			}

			// Wrapping the error, as done for exporter warnings, must not leak anything.
			assertNoMarkers(t, fmt.Errorf("warning: %w", err))
		})
	}
}

func TestListSubaccountApiCredentialsCanceled(t *testing.T) {
	client := NewClient(writeFakeCLI(t, "echo '"+stdoutMarker+"'\necho '"+stderrMarker+"' >&2\nexit 1\n"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := client.ListSubaccountApiCredentials(ctx, "sa-1")
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "btp CLI list security/api-credential for subaccount sa-1 was canceled")
	assertNoMarkers(t, err)
}

func TestListSubaccountApiCredentialsSuccess(t *testing.T) {
	client := NewClient(writeFakeCLI(t, `echo 'diagnostics `+stderrMarker+`' >&2
echo '[{"name":"cred","read-only":true,"credential-type":"secret","clientsecret":"`+stdoutMarker+`"}]'
`))

	credentials, err := client.ListSubaccountApiCredentials(t.Context(), "sa-1")
	require.NoError(t, err)
	readOnly := true
	require.Equal(t, []ApiCredential{{Name: "cred", ReadOnly: &readOnly, CredentialType: "secret"}}, credentials)
}

func assertNoMarkers(t *testing.T, err error) {
	t.Helper()
	for _, msg := range []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err)} {
		require.NotContains(t, msg, stdoutMarker)
		require.NotContains(t, msg, stderrMarker)
	}
}

func writeFakeCLI(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "btp")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755))
	return path
}
