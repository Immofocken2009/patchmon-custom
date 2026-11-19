package commands

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
)

type rebootHarness struct {
	runs   [][]string
	sleeps []time.Duration
	runErr error
	hook   func() // runs inside the simulated delay
}

func newRebootHarness(t *testing.T) *rebootHarness {
	t.Helper()
	h := &rebootHarness{}
	prevLogger := logger
	logger = logrus.New()
	prev := struct {
		goos  string
		look  func(string) (string, error)
		sleep func(time.Duration)
		now   func() time.Time
		run   func(context.Context, string, ...string) error
	}{rebootGOOS, rebootLookPath, rebootSleep, rebootNow, rebootRun}
	rebootGOOS = "linux"
	rebootLookPath = func(n string) (string, error) {
		if n == "systemctl" {
			return "/usr/bin/systemctl", nil
		}
		return "", errors.New("not found")
	}
	rebootSleep = func(d time.Duration) {
		h.sleeps = append(h.sleeps, d)
		if h.hook != nil {
			h.hook()
		}
	}
	rebootNow = time.Now
	rebootRun = func(_ context.Context, name string, args ...string) error {
		h.runs = append(h.runs, append([]string{name}, args...))
		return h.runErr
	}
	rebootState.mu.Lock()
	rebootState.last = time.Time{}
	rebootState.mu.Unlock()
	t.Cleanup(func() {
		logger = prevLogger
		rebootGOOS, rebootLookPath, rebootSleep, rebootNow, rebootRun = prev.goos, prev.look, prev.sleep, prev.now, prev.run
		patchUpdateMu.Lock()
		activePatchRuns, agentUpdating = 0, false
		patchUpdateMu.Unlock()
	})
	return h
}

func TestCustomRebootCommandSelection(t *testing.T) {
	has := func(names ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			for _, x := range names {
				if x == n {
					return "/bin/" + n, nil
				}
			}
			return "", errors.New("missing")
		}
	}
	cases := []struct {
		goos string
		look func(string) (string, error)
		want string
		bad  bool
	}{
		{"linux", has("systemctl", "reboot"), "systemctl reboot", false},
		{"linux", has("reboot"), "reboot", false},
		{"linux", has("shutdown"), "shutdown -r now", false},
		{"linux", has(), "", true},
		{"freebsd", has(), "shutdown -r now", false},
		{"windows", has(), "shutdown /r /t 0 /c Reboot requested via PatchMon", false},
	}
	for i, c := range cases {
		name, args, err := customRebootCommand(c.goos, c.look)
		got := name
		for _, a := range args {
			got += " " + a
		}
		if (err != nil) != c.bad || (!c.bad && got != c.want) {
			t.Errorf("case %d: got %q err=%v, want %q bad=%v", i, got, err, c.want, c.bad)
		}
	}
}

func TestClampRebootDelay(t *testing.T) {
	for in, want := range map[int]int{-1: 5, 0: 5, 7: 7, 300: 300, 99999: 300} {
		if got := clampRebootDelay(in); got != want {
			t.Errorf("clampRebootDelay(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestHandleCustomReboot_RunsAfterDelay(t *testing.T) {
	h := newRebootHarness(t)
	handleCustomReboot(9)
	if len(h.sleeps) != 1 || h.sleeps[0] != 9*time.Second {
		t.Fatalf("sleeps: %v", h.sleeps)
	}
	if len(h.runs) != 1 || h.runs[0][0] != "systemctl" || h.runs[0][1] != "reboot" {
		t.Fatalf("runs: %v", h.runs)
	}
}

func TestHandleCustomReboot_RefusesDuringPatchRunOrUpdate(t *testing.T) {
	h := newRebootHarness(t)
	patchUpdateMu.Lock()
	activePatchRuns = 1
	patchUpdateMu.Unlock()
	handleCustomReboot(1)
	patchUpdateMu.Lock()
	activePatchRuns, agentUpdating = 0, true
	patchUpdateMu.Unlock()
	handleCustomReboot(1)
	if len(h.runs) != 0 || len(h.sleeps) != 0 {
		t.Fatalf("must not reboot: runs=%v sleeps=%v", h.runs, h.sleeps)
	}
}

func TestHandleCustomReboot_CancelsWhenPatchRunStartsDuringDelay(t *testing.T) {
	h := newRebootHarness(t)
	h.hook = func() {
		patchUpdateMu.Lock()
		activePatchRuns = 1
		patchUpdateMu.Unlock()
	}
	handleCustomReboot(5)
	if len(h.runs) != 0 {
		t.Fatalf("a run started during the delay, reboot must be cancelled: %v", h.runs)
	}
	// and the claim was released, so a later request is possible
	h.hook = nil
	patchUpdateMu.Lock()
	activePatchRuns = 0
	patchUpdateMu.Unlock()
	handleCustomReboot(5)
	if len(h.runs) != 1 {
		t.Fatalf("retry after cancel must work: %v", h.runs)
	}
}

func TestHandleCustomReboot_CooldownAndFailureRelease(t *testing.T) {
	h := newRebootHarness(t)
	handleCustomReboot(5)
	handleCustomReboot(5) // repeated request: ignored
	if len(h.runs) != 1 {
		t.Fatalf("second request inside the cooldown must be ignored: %v", h.runs)
	}

	h2 := newRebootHarness(t)
	h2.runErr = errors.New("boom")
	handleCustomReboot(5)
	h2.runErr = nil
	handleCustomReboot(5) // first command failed: claim released, retry allowed
	if len(h2.runs) != 2 {
		t.Fatalf("after a failed command a retry must be possible: %v", h2.runs)
	}
}

func TestHandleCustomReboot_NoCommandAvailable(t *testing.T) {
	h := newRebootHarness(t)
	rebootLookPath = func(string) (string, error) { return "", errors.New("missing") }
	handleCustomReboot(5)
	if len(h.runs) != 0 || len(h.sleeps) != 0 {
		t.Fatalf("nothing to run: %v %v", h.runs, h.sleeps)
	}
}
