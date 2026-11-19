package routes

import (
	"net/http"
	"sync"
	"time"

	"github.com/PatchMon/PatchMon/server-source-code/internal/custompatch"
	"github.com/go-chi/chi/v5"
)

// agentMessenger is the part of agentregistry.Registry the reboot route needs.
type agentMessenger interface {
	IsConnected(apiID string) bool
	SendJSON(apiID string, v any) error
}

const (
	// The agent waits this long before rebooting so the websocket can settle.
	rebootDelaySec = 5
	// Protects against double clicks and click storms on one host.
	rebootCooldown = 60 * time.Second
)

type rebootGuard struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// allow records an attempt and reports whether it is outside the cooldown.
func (g *rebootGuard) allow(hostID string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.last == nil {
		g.last = map[string]time.Time{}
	}
	if t, ok := g.last[hostID]; ok && now.Sub(t) < rebootCooldown {
		return false
	}
	g.last[hostID] = now
	return true
}

// rebootHost handles POST /custom/hosts/{hostId}/reboot.
//
// Refuses (never queues): unknown host, agent without reboot support, agent
// offline, an active patch run on the host, or a repeated request within the
// cooldown. On success the agent receives {"type":"reboot_host","delay_s":5}.
func (a *api) rebootHost(w http.ResponseWriter, r *http.Request) {
	hostID := chi.URLParam(r, "hostId")
	if !idPattern.MatchString(hostID) {
		writeErr(w, http.StatusBadRequest, "Invalid host id")
		return
	}
	if a.agents == nil {
		writeErr(w, http.StatusServiceUnavailable, "Agent connection registry unavailable")
		return
	}
	db, ok := a.db(r)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "Custom patch extension unavailable")
		return
	}
	info, err := custompatch.GetHostInfo(r.Context(), db, hostID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load host")
		return
	}
	if info == nil {
		writeErr(w, http.StatusNotFound, "Host not found")
		return
	}
	if !custompatch.CanRebootAgentVersion(info.AgentVersion) {
		writeErr(w, http.StatusConflict, "The agent on this host is too old to reboot it. Update the agent to a -custom.2 or newer build first.")
		return
	}
	if info.ApiID == "" || !a.agents.IsConnected(info.ApiID) {
		writeErr(w, http.StatusConflict, "The agent on this host is offline")
		return
	}
	active, err := db.Queries.HostHasActivePatchRun(r.Context(), hostID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to check for active patch runs")
		return
	}
	if active {
		writeErr(w, http.StatusConflict, "A patch run is active on this host. Wait until it has finished.")
		return
	}
	if !a.reboots.allow(hostID, time.Now()) {
		writeErr(w, http.StatusTooManyRequests, "A reboot was requested for this host a moment ago")
		return
	}

	msg := map[string]any{"type": "reboot_host", "delay_s": rebootDelaySec}
	if err := a.agents.SendJSON(info.ApiID, msg); err != nil {
		a.recordResult(r, custompatch.EventReboot, hostID, false, map[string]any{"error": "send failed"})
		writeErr(w, http.StatusBadGateway, "Could not reach the agent")
		return
	}
	a.recordResult(r, custompatch.EventReboot, hostID, true, map[string]any{
		"agent_version": derefStr(info.AgentVersion),
		"delay_s":       rebootDelaySec,
	})
	writeJSON(w, http.StatusAccepted, map[string]any{"requested": true, "delay_s": rebootDelaySec})
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
