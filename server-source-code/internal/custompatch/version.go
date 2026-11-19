package custompatch

import (
	"strconv"
	"strings"
)

// Agent build numbers ("-custom.N") at which a feature first exists. A stock
// agent silently drops unknown websocket fields/messages, so the server must
// know in advance and refuse to pretend that something happened.
const (
	MinCustomBuild = 1 // x_custom_command in run_patch
	MinRebootBuild = 2 // reboot_host message
)

// CustomBuild returns N for an agent version such as "2.1.9-custom.N", or 0 when
// the version does not come from this extension's agent.
func CustomBuild(v *string) int {
	if v == nil {
		return 0
	}
	s := strings.TrimPrefix(strings.TrimSpace(*v), "v")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	i := strings.IndexByte(s, '-')
	if i < 0 {
		return 0
	}
	pre := s[i+1:]
	const prefix = "custom."
	if !strings.HasPrefix(pre, prefix) {
		return 0
	}
	n, err := strconv.Atoi(strings.SplitN(pre[len(prefix):], ".", 2)[0])
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// IsCapableAgentVersion reports whether the agent can run a custom command.
func IsCapableAgentVersion(v *string) bool { return CustomBuild(v) >= MinCustomBuild }

// CanRebootAgentVersion reports whether the agent understands reboot_host.
func CanRebootAgentVersion(v *string) bool { return CustomBuild(v) >= MinRebootBuild }
