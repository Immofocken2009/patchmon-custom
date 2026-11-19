package custompatch

import (
	"testing"

	"github.com/PatchMon/PatchMon/server-source-code/internal/util"
)

// The custom agent is versioned "<next upstream patch>-custom.N". The server
// offers an update when its bundled agent version outranks the host's, so these
// orderings are what makes the rollout, and the later hand-back to stock agents,
// work without any special casing.
func TestCustomAgentVersionOrdering(t *testing.T) {
	gt := func(a, b string) {
		t.Helper()
		if util.CompareVersions(a, b) <= 0 {
			t.Errorf("expected %s > %s", a, b)
		}
	}
	// Existing stock hosts (2.1.8) are offered the custom build.
	gt("2.1.9-custom.1", "2.1.8")
	// A newer custom build replaces an older one.
	gt("2.1.9-custom.2", "2.1.9-custom.1")
	gt("2.1.9-custom.10", "2.1.9-custom.9")
	// The next official release outranks the custom build, so after switching
	// back to the official image (or after upstream releases) hosts move to the
	// stock agent instead of being stuck on a stale custom one.
	gt("2.1.9", "2.1.9-custom.5")
	gt("2.1.10", "2.1.9-custom.5")
	// A rebuilt custom agent on the next base outranks the old stock release.
	gt("2.1.10-custom.1", "2.1.9")

	// And every custom version must be recognised as capable.
	for _, v := range []string{"2.1.9-custom.1", "2.1.10-custom.3", "3.0.0-custom.1"} {
		s := v
		if !IsCapableAgentVersion(&s) {
			t.Errorf("%s must be capable", v)
		}
	}
}
