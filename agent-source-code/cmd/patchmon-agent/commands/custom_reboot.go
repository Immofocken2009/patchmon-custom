package commands

// Reboot on request (extension, not part of upstream PatchMon).
//
// A custom server sends {"type":"reboot_host","delay_s":N} over the agent
// websocket. A stock server never does, a stock agent ignores the message.
//
// Safety rules, all enforced here as well as on the server (the agent never
// trusts the wire):
//   - never while a patch run is active or an agent update is running, checked
//     again after the delay, because a run may have started meanwhile;
//   - only one reboot request per cooldown window;
//   - the delay is clamped, so a bad message cannot reboot "now" without warning
//     or park the request for hours.

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	customRebootDefaultDelay = 5
	customRebootMaxDelay     = 300
	customRebootCooldown     = 5 * time.Minute
	customRebootCmdTimeout   = 60 * time.Second
)

// Indirections so the tests never reboot anything.
var (
	rebootGOOS     = runtime.GOOS
	rebootLookPath = exec.LookPath
	rebootSleep    = time.Sleep
	rebootNow      = time.Now
	rebootRun      = func(ctx context.Context, name string, args ...string) error {
		out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
)

var rebootState struct {
	mu   sync.Mutex
	last time.Time
}

// customRebootCommand picks the command that restarts this host.
func customRebootCommand(goos string, lookPath func(string) (string, error)) (string, []string, error) {
	switch goos {
	case "windows":
		return "shutdown", []string{"/r", "/t", "0", "/c", "Reboot requested via PatchMon"}, nil
	case "freebsd":
		return "shutdown", []string{"-r", "now"}, nil
	}
	if _, err := lookPath("systemctl"); err == nil {
		return "systemctl", []string{"reboot"}, nil
	}
	if _, err := lookPath("reboot"); err == nil {
		return "reboot", nil, nil
	}
	if _, err := lookPath("shutdown"); err == nil {
		return "shutdown", []string{"-r", "now"}, nil
	}
	return "", nil, errors.New("no reboot command found (systemctl, reboot, shutdown)")
}

func clampRebootDelay(sec int) int {
	switch {
	case sec <= 0:
		return customRebootDefaultDelay
	case sec > customRebootMaxDelay:
		return customRebootMaxDelay
	}
	return sec
}

// rebootBlocked reports why a reboot must not happen right now ("" = allowed).
func rebootBlocked() string {
	patchUpdateMu.Lock()
	defer patchUpdateMu.Unlock()
	switch {
	case activePatchRuns > 0:
		return "a patch run is active"
	case agentUpdating:
		return "an agent update is running"
	}
	return ""
}

// claimReboot enforces the cooldown; it returns false for a repeated request.
func claimReboot() bool {
	rebootState.mu.Lock()
	defer rebootState.mu.Unlock()
	now := rebootNow()
	if !rebootState.last.IsZero() && now.Sub(rebootState.last) < customRebootCooldown {
		return false
	}
	rebootState.last = now
	return true
}

func releaseReboot() {
	rebootState.mu.Lock()
	rebootState.last = time.Time{}
	rebootState.mu.Unlock()
}

// handleCustomReboot is the single entry point (CUSTOM-PATCH hook in serve.go).
// It blocks for the delay, so call it in a goroutine.
func handleCustomReboot(delaySec int) {
	if why := rebootBlocked(); why != "" {
		logger.Warn("Reboot request refused: " + why)
		return
	}
	name, args, err := customRebootCommand(rebootGOOS, rebootLookPath)
	if err != nil {
		logger.WithError(err).Warn("Reboot request refused")
		return
	}
	if !claimReboot() {
		logger.Warn("Reboot request ignored: another reboot was requested moments ago")
		return
	}

	delay := clampRebootDelay(delaySec)
	logger.WithField("delay_s", delay).Info("Reboot requested by server")
	rebootSleep(time.Duration(delay) * time.Second)

	// A patch run may have started during the delay.
	if why := rebootBlocked(); why != "" {
		releaseReboot()
		logger.Warn("Reboot cancelled: " + why)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), customRebootCmdTimeout)
	defer cancel()
	if err := rebootRun(ctx, name, args...); err != nil {
		releaseReboot()
		logger.WithError(err).Warn("Reboot command failed")
		return
	}
	logger.Info("Reboot command issued")
	// The cooldown stays claimed: the host is going down, a second command
	// would only race it.
}
