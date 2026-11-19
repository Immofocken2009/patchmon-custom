//go:build windows

package commands

import (
	"context"
	"errors"
	"io"
)

// Custom commands are not supported on Windows hosts.
func runCustomShell(_ context.Context, _ string, _ []string, _ io.Writer) (int, error) {
	return -1, errors.New("custom commands are not supported on Windows")
}
