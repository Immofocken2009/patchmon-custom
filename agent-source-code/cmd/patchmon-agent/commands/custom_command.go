package commands

// Custom post-patch command (extension, not part of upstream PatchMon).
//
// The server (custom build) adds an "x_custom_command" object to the run_patch
// websocket message. The spec is parked in a registry keyed by patch run id so
// that runPatch / wsMsg keep their upstream signatures; runCustomPost then
// executes it right after the package-manager step, inside the run's streaming
// output. A stock server never sends the field, a stock agent never reads it.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	customCmdMaxBytes   = 16 * 1024
	customCmdMinTimeout = 60
	customCmdMaxTimeout = 1800
	customCmdDefTimeout = 600
	customCmdRegistryTT = 6 * time.Hour
)

// customCommandSpec is the x_custom_command object of the run_patch message.
type customCommandSpec struct {
	Cmd        string `json:"cmd"`
	TimeoutSec int    `json:"timeout_s"`
	Phase      string `json:"phase"`
}

type customCommandEntry struct {
	spec    customCommandSpec
	dryOnly bool // server flagged a pending command during a dry run: never executed
	added   time.Time
}

var customCommands sync.Map // patch run id -> customCommandEntry

// registerCustomCommand parks the spec of one run. Called from the run_patch
// websocket handler (CUSTOM-PATCH hook); a nil spec without dry flag is a no-op.
func registerCustomCommand(runID string, spec *customCommandSpec, dryOnly bool) {
	if runID == "" || (spec == nil && !dryOnly) {
		return
	}
	now := time.Now()
	customCommands.Range(func(k, v any) bool {
		if e, ok := v.(customCommandEntry); ok && now.Sub(e.added) > customCmdRegistryTT {
			customCommands.Delete(k)
		}
		return true
	})
	e := customCommandEntry{dryOnly: dryOnly, added: now}
	if spec != nil {
		e.spec = *spec
	}
	customCommands.Store(runID, e)
}

func customCommandSHA256(cmd string) string {
	sum := sha256.Sum256([]byte(cmd))
	return hex.EncodeToString(sum[:])
}

// validateCustomSpec re-checks what the server already validated; the agent
// never trusts the wire.
func validateCustomSpec(s customCommandSpec) (timeout time.Duration, err error) {
	if s.Phase != "post" {
		return 0, fmt.Errorf("unsupported phase %q", s.Phase)
	}
	if strings.TrimSpace(s.Cmd) == "" {
		return 0, fmt.Errorf("empty command")
	}
	if len(s.Cmd) > customCmdMaxBytes {
		return 0, fmt.Errorf("command too long (%d bytes)", len(s.Cmd))
	}
	if !utf8.ValidString(s.Cmd) || strings.ContainsRune(s.Cmd, 0) {
		return 0, fmt.Errorf("command contains invalid characters")
	}
	t := s.TimeoutSec
	switch {
	case t <= 0:
		t = customCmdDefTimeout
	case t < customCmdMinTimeout:
		t = customCmdMinTimeout
	case t > customCmdMaxTimeout:
		t = customCmdMaxTimeout
	}
	return time.Duration(t) * time.Second, nil
}

// runCustomPost runs the parked post-patch command, if any, and returns the
// (possibly updated) step error. It is the single CUSTOM-PATCH hook inside
// runPatch, placed after the package-manager step and before the final flush.
//
//   - never runs on dry runs, after a failed package step, or once the run was
//     stopped / timed out;
//   - never prints the command text, only its SHA-256, because run output is
//     visible to everybody who can view hosts;
//   - always prints a sentinel line "[custom-command] result exit=<n>" that the
//     UI uses to tell "executed" from "silently dropped by an old agent".
func runCustomPost(ctx context.Context, sink *streamSink, env []string, runID, patchType string, dryRun bool, stepErr error) error {
	v, ok := customCommands.LoadAndDelete(runID)
	if !ok {
		return stepErr
	}
	entry := v.(customCommandEntry)

	note := func(format string, a ...any) {
		sink.WriteString("\n[custom-command] " + fmt.Sprintf(format, a...) + "\n")
		sink.Flush()
	}

	if entry.dryOnly || dryRun {
		note("a command is pending for this host; it is not executed in a dry run")
		return stepErr
	}
	timeout, err := validateCustomSpec(entry.spec)
	if err != nil {
		note("refused: %v", err)
		note("result exit=refused")
		if stepErr != nil {
			return stepErr
		}
		return fmt.Errorf("custom command refused: %w", err)
	}
	sum := customCommandSHA256(entry.spec.Cmd)

	if stepErr != nil {
		note("skipped (sha256=%s): the package update failed", sum)
		return stepErr
	}
	if _, stopped := patchRunStopped.Load(runID); stopped || ctx.Err() != nil {
		note("skipped (sha256=%s): the run was stopped or timed out", sum)
		return stepErr
	}
	if dl, has := ctx.Deadline(); has {
		if rem := time.Until(dl); rem < timeout {
			timeout = rem
		}
	}
	if timeout <= 0 {
		note("skipped (sha256=%s): no time left in this run", sum)
		return fmt.Errorf("custom command skipped: no time left in this run")
	}

	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmdEnv := append(append([]string{}, env...),
		"DEBIAN_FRONTEND=noninteractive",
		"PATCHMON_PATCH_RUN_ID="+runID,
		"PATCHMON_PATCH_TYPE="+patchType,
		"PATCHMON_PHASE=post",
	)
	note("phase=post sha256=%s bytes=%d timeout=%ds", sum, len(entry.spec.Cmd), int(timeout.Seconds()))

	code, runErr := runCustomShell(cctx, entry.spec.Cmd, cmdEnv, &stepStream{sink: sink})
	sink.Flush()

	_, stopped := patchRunStopped.Load(runID)
	switch {
	case stopped:
		note("result exit=interrupted")
		return stepErr // wasStopped decides the final stage
	case ctx.Err() != nil:
		note("result exit=interrupted")
		return fmt.Errorf("custom command interrupted: the run timed out")
	case cctx.Err() != nil:
		note("result exit=timeout")
		return fmt.Errorf("custom command timed out after %s", timeout.Round(time.Second))
	case runErr != nil:
		note("result exit=%d", code)
		return fmt.Errorf("custom command failed (exit %d)", code)
	}
	note("result exit=0")
	return stepErr
}
