//go:build !windows

package commands

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func newTestSink() (*streamSink, *strings.Builder) {
	var sb strings.Builder
	return newStreamSink(nil, "run-test", &sb), &sb
}

func spec(cmd string) *customCommandSpec {
	return &customCommandSpec{Cmd: cmd, TimeoutSec: 60, Phase: "post"}
}

func run(t *testing.T, ctx context.Context, id string, dry bool, stepErr error) (error, string) {
	t.Helper()
	sink, out := newTestSink()
	err := runCustomPost(ctx, sink, []string{"PATH=/usr/bin:/bin"}, id, "patch_all", dry, stepErr)
	sink.Flush()
	return err, out.String()
}

func TestCustomPost_NoSpecIsNoop(t *testing.T) {
	sentinel := errors.New("keep me")
	err, out := run(t, context.Background(), "none", false, sentinel)
	if err != sentinel || out != "" {
		t.Fatalf("err=%v out=%q", err, out)
	}
}

func TestCustomPost_SuccessRunsAsShellAndHidesCommand(t *testing.T) {
	registerCustomCommand("ok", spec("echo SECRET-OUT; echo run=$PATCHMON_PATCH_RUN_ID phase=$PATCHMON_PHASE type=$PATCHMON_PATCH_TYPE; pwd"), false)
	err, out := run(t, context.Background(), "ok", false, nil)
	if err != nil {
		t.Fatalf("err=%v out=%s", err, out)
	}
	for _, want := range []string{"SECRET-OUT", "run=ok phase=post type=patch_all", "\n/\n", "[custom-command] result exit=0", "sha256="} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "echo SECRET-OUT; echo run=") {
		t.Errorf("command text must not be echoed:\n%s", out)
	}
	if _, ok := customCommands.Load("ok"); ok {
		t.Error("registry entry must be consumed")
	}
}

func TestCustomPost_FailureExitCode(t *testing.T) {
	registerCustomCommand("fail", spec("echo boom; exit 3"), false)
	err, out := run(t, context.Background(), "fail", false, nil)
	if err == nil || !strings.Contains(err.Error(), "exit 3") || !strings.Contains(out, "result exit=3") {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

func TestCustomPost_SkippedWhenPackageStepFailed(t *testing.T) {
	registerCustomCommand("skip", spec("echo should-not-run"), false)
	stepErr := errors.New("apt failed")
	err, out := run(t, context.Background(), "skip", false, stepErr)
	if err != stepErr || strings.Contains(out, "should-not-run") || !strings.Contains(out, "skipped") {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

func TestCustomPost_DryRunNeverExecutes(t *testing.T) {
	registerCustomCommand("dry", spec("echo should-not-run"), false)
	err, out := run(t, context.Background(), "dry", true, nil)
	if err != nil || strings.Contains(out, "should-not-run") || !strings.Contains(out, "dry run") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	registerCustomCommand("dry2", nil, true)
	if err, out = run(t, context.Background(), "dry2", false, nil); err != nil || !strings.Contains(out, "dry run") {
		t.Fatalf("dry-only entry: err=%v out=%s", err, out)
	}
}

func TestCustomPost_RefusesBadSpec(t *testing.T) {
	registerCustomCommand("bad", &customCommandSpec{Cmd: "echo x", Phase: "pre"}, false)
	err, out := run(t, context.Background(), "bad", false, nil)
	if err == nil || !strings.Contains(out, "result exit=refused") {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

func TestRunCustomShell_CancelKillsChildren(t *testing.T) {
	old := customKillGrace
	customKillGrace = 500 * time.Millisecond
	defer func() { customKillGrace = old }()

	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	var sb strings.Builder
	start := time.Now()
	_, err := runCustomShell(ctx, "sleep 600 & sleep 600 & wait", []string{"PATH=/usr/bin:/bin"}, &sb)
	if err == nil {
		t.Fatal("cancelled command must report an error")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("children were not killed in time (%v)", time.Since(start))
	}
}

func TestCustomPost_TimeoutIsReported(t *testing.T) {
	old := customKillGrace
	customKillGrace = 300 * time.Millisecond
	defer func() { customKillGrace = old }()

	// A spec timeout below the minimum is clamped to 60s, so cut the run context instead.
	registerCustomCommand("to", spec("sleep 600"), false)
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	start := time.Now()
	err, out := run(t, ctx, "to", false, nil)
	if err == nil || !strings.Contains(out, "result exit=") || time.Since(start) > 10*time.Second {
		t.Fatalf("err=%v out=%s elapsed=%v", err, out, time.Since(start))
	}
}

func TestValidateCustomSpec(t *testing.T) {
	cases := []struct {
		s    customCommandSpec
		want time.Duration
		bad  bool
	}{
		{customCommandSpec{Cmd: "x", Phase: "post"}, 600 * time.Second, false},
		{customCommandSpec{Cmd: "x", Phase: "post", TimeoutSec: 5}, 60 * time.Second, false},
		{customCommandSpec{Cmd: "x", Phase: "post", TimeoutSec: 99999}, 1800 * time.Second, false},
		{customCommandSpec{Cmd: "x", Phase: "pre"}, 0, true},
		{customCommandSpec{Cmd: " ", Phase: "post"}, 0, true},
		{customCommandSpec{Cmd: strings.Repeat("a", customCmdMaxBytes+1), Phase: "post"}, 0, true},
		{customCommandSpec{Cmd: "a\x00b", Phase: "post"}, 0, true},
	}
	for i, c := range cases {
		d, err := validateCustomSpec(c.s)
		if (err != nil) != c.bad || (!c.bad && d != c.want) {
			t.Errorf("case %d: d=%v err=%v", i, d, err)
		}
	}
}
