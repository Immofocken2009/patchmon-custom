package custompatch

import (
	"strconv"
	"strings"
)

// MinCustomBuild is the lowest "-custom.N" agent build that understands the
// x_custom_command field of the run_patch message.
const MinCustomBuild = 1

// IsCapableAgentVersion reports whether an agent version string such as
// "2.1.9-custom.1" comes from this extension's agent. A stock agent silently
// drops unknown run_patch fields, so the server must know in advance and refuse
// to pretend that a command ran.
func IsCapableAgentVersion(v *string) bool {
	if v == nil {
		return false
	}
	s := strings.TrimPrefix(strings.TrimSpace(*v), "v")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	i := strings.IndexByte(s, '-')
	if i < 0 {
		return false
	}
	pre := s[i+1:]
	const prefix = "custom."
	if !strings.HasPrefix(pre, prefix) {
		return false
	}
	n, err := strconv.Atoi(strings.SplitN(pre[len(prefix):], ".", 2)[0])
	return err == nil && n >= MinCustomBuild
}
