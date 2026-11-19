//go:build !windows

package commands

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"syscall"
	"time"
)

// customKillGrace is how long a command gets between SIGTERM and SIGKILL.
var customKillGrace = 10 * time.Second

// runCustomShell runs command with /bin/sh -c as the agent user (root), in its
// own process group so that stop/timeout takes down every child, not only the
// shell. stdout and stderr share one writer so lines are not interleaved
// mid-write. stdin is /dev/null, cwd is /.
func runCustomShell(ctx context.Context, command string, env []string, out io.Writer) (int, error) {
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Env = env
	cmd.Dir = "/"
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A background child may keep the pipe open after the shell exits; do not
	// hang on it forever.
	cmd.WaitDelay = customKillGrace

	if err := cmd.Start(); err != nil {
		return -1, err
	}
	pgid := cmd.Process.Pid

	done := make(chan struct{})
	go func() {
		select {
		case <-done:
		case <-ctx.Done():
			_ = syscall.Kill(-pgid, syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(customKillGrace):
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		}
	}()

	err := cmd.Wait()
	close(done)
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // exited cleanly, only its pipes outlived it
	}
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), err
	}
	return -1, err
}
