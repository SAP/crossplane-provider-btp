package btpcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
)

// BtpCli represents a BTP CLI wrapper
type BtpCli struct {
	// Path to the btp CLI executable
	BtpPath string
	// Global account to use
	GlobalAccount string
}

// NewClient creates a new BTP CLI client
func NewClient(btpPath string) *BtpCli {
	if btpPath == "" {
		btpPath = "btp" // assumes btp is in PATH
	}
	return &BtpCli{
		BtpPath: btpPath,
	}
}

// Execute runs a btp CLI command and returns the output
func (c *BtpCli) Execute(ctx context.Context, args ...string) ([]byte, error) {
	logCommand(ctx, c.BtpPath, args...)
	cmd := exec.CommandContext(ctx, c.BtpPath, args...)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("btp CLI error: %w, output: %s", err, string(output))
	}

	return output, nil
}

// ExecuteJSON runs a command with --format json and unmarshals the result
func (c *BtpCli) ExecuteJSON(ctx context.Context, result interface{}, args ...string) error {
	// Add '--format json' flag in front of everything else
	args = append([]string{"--format", "json"}, args...)

	output, err := c.Execute(ctx, args...)
	if err != nil {
		return err
	}

	return json.Unmarshal(output, result)
}

// ErrUnexpectedResponse indicates that the output of a sensitive command could
// not be decoded. The decoding error itself is not retained, as it may quote
// parts of the output.
var ErrUnexpectedResponse = errors.New("unexpected btp CLI response format")

// SensitiveCommandError describes a failed btp CLI command whose output may
// contain credential material. It only carries the operation, the subaccount ID
// and the exit status; the CLI output is never part of the error.
type SensitiveCommandError struct {
	// Operation is the btp CLI action and object, e.g. "list security/api-credential".
	Operation string
	// SubaccountID is the subaccount the command was executed for.
	SubaccountID string
	// ExitCode is the exit code of the CLI, or -1 if it did not exit normally.
	ExitCode int
	// err is the cause of the failure. It never contains CLI output.
	err error
}

func (e *SensitiveCommandError) Error() string {
	var exitErr *exec.ExitError
	var reason string
	switch {
	case errors.Is(e.err, ErrUnexpectedResponse):
		reason = "returned an unexpected response format"
	case errors.Is(e.err, context.DeadlineExceeded):
		reason = "timed out"
	case errors.Is(e.err, context.Canceled):
		reason = "was canceled"
	case errors.As(e.err, &exitErr):
		reason = fmt.Sprintf("exited with code %d", e.ExitCode)
	default:
		reason = fmt.Sprintf("failed: %v", e.err)
	}
	return fmt.Sprintf("btp CLI %s for subaccount %s %s (output omitted)", e.Operation, e.SubaccountID, reason)
}

func (e *SensitiveCommandError) Unwrap() error { return e.err }

// ExecuteSensitiveJSON runs a command with --format json whose output may
// contain credential material and unmarshals stdout into result. Unlike
// ExecuteJSON, the raw CLI output never ends up in the returned error: stderr is
// discarded and stdout is only used for decoding. Failures are reported as
// *SensitiveCommandError.
func (c *BtpCli) ExecuteSensitiveJSON(ctx context.Context, result interface{}, operation, subaccountID string, args ...string) error {
	args = append([]string{"--format", "json"}, args...)
	logCommand(ctx, c.BtpPath, args...)

	var stdout bytes.Buffer
	cmd := exec.CommandContext(ctx, c.BtpPath, args...)
	cmd.Stdout = &stdout
	// A nil Stderr connects stderr to the null device. Stderr must not be
	// captured, as exec.ExitError would otherwise retain it.
	cmd.Stderr = nil

	newErr := func(cause error) error {
		exitCode := -1
		var exitErr *exec.ExitError
		if errors.As(cause, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
		return &SensitiveCommandError{Operation: operation, SubaccountID: subaccountID, ExitCode: exitCode, err: cause}
	}

	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return newErr(errors.Join(ctxErr, err))
		}
		return newErr(err)
	}
	if err := json.Unmarshal(stdout.Bytes(), result); err != nil {
		return newErr(ErrUnexpectedResponse)
	}
	return nil
}

func logCommand(ctx context.Context, command string, args ...string) {
	masked := make([]string, len(args))
	copy(masked, args)
	for i, arg := range masked {
		// Simple masking for sensitive flags
		if arg == "--password" || arg == "--user" || arg == "--jwt" {
			if i+1 < len(args) {
				masked[i+1] = "****"
			}
		}
	}
	slog.DebugContext(ctx, "Executing BTP CLI command", "name", command, "args", masked)
}
