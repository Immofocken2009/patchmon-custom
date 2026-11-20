// Package routes exposes the HTTP API of the custom patch-command extension.
// Kept separate from package custompatch so the queue package can import the core
// without an import cycle through middleware.
package routes

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/PatchMon/PatchMon/server-source-code/internal/agentregistry"
	"github.com/PatchMon/PatchMon/server-source-code/internal/custompatch"
	"github.com/PatchMon/PatchMon/server-source-code/internal/database"
	"github.com/PatchMon/PatchMon/server-source-code/internal/middleware"
	"github.com/PatchMon/PatchMon/server-source-code/internal/store"
	"github.com/go-chi/chi/v5"
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const maxBulkHosts = 500

type api struct {
	dbp     database.DBProvider
	audit   *store.AuditLogsStore
	agents  agentMessenger
	reboots *rebootGuard
	updater *updaterClient
}

// Mount registers the routes below /custom on r (must be the authenticated group).
// Reading and writing need can_manage_patching; setting a command additionally
// needs can_manage_settings, because a command runs as root on the host.
func Mount(r chi.Router, dbp database.DBProvider, perms *store.PermissionsStore, audit *store.AuditLogsStore, agents *agentregistry.Registry) {
	a := &api{dbp: dbp, audit: audit, reboots: &rebootGuard{}, updater: newUpdaterFromEnv()}
	if agents != nil {
		a.agents = agents
	}
	patching := middleware.RequirePermission("can_manage_patching", perms)
	settings := middleware.RequirePermission("can_manage_settings", perms)

	r.Route("/custom", func(r chi.Router) {
		r.With(patching).Get("/hosts/{hostId}/patch-command", a.getHost)
		r.With(patching, settings).Put("/hosts/{hostId}/patch-command", a.putHost)
		r.With(patching, settings).Delete("/hosts/{hostId}/patch-command", a.deleteHost)
		r.With(patching, settings).Post("/hosts/{hostId}/reboot", a.rebootHost)
		r.With(settings).Get("/updater/status", a.updaterStatus)
		r.With(settings).Post("/updater/run", a.updaterRun)
		r.With(patching).Get("/autopatch/groups", a.listAutoGroups)
		r.With(patching, settings).Put("/autopatch/groups/{groupId}", a.putAutoGroup)
		r.With(patching).Get("/patch-commands", a.listHosts)
		r.With(patching).Get("/patching/runs/{runId}/command", a.getRun)
		r.With(patching, settings).Post("/patching/runs/{runId}/command/rearm", a.rearm)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (a *api) db(r *http.Request) (*database.DB, bool) {
	db := a.dbp.DB(r.Context())
	if db == nil {
		return nil, false
	}
	if err := custompatch.EnsureSchema(r.Context(), db); err != nil {
		return nil, false
	}
	return db, true
}

func actor(r *http.Request) string {
	id, _ := r.Context().Value(middleware.UserIDKey).(string)
	return id
}

// recordResult writes a host-level audit entry with an explicit outcome.
func (a *api) recordResult(r *http.Request, event, hostID string, success bool, extra map[string]any) {
	meta := map[string]any{"host_id": hostID}
	for k, v := range extra {
		meta[k] = v
	}
	_ = a.audit.Record(r.Context(), store.AuditEntry{
		Event: event, ActorUserID: actor(r), IPAddress: r.RemoteAddr, Success: success, Metadata: meta,
	})
}

func (a *api) record(r *http.Request, event, hostID, runID, command string, extra map[string]any) {
	meta := map[string]any{"host_id": hostID}
	if runID != "" {
		meta["patch_run_id"] = runID
	}
	if command != "" {
		meta["sha256"] = custompatch.SHA256Hex(command)
	}
	for k, v := range extra {
		meta[k] = v
	}
	_ = a.audit.Record(r.Context(), store.AuditEntry{
		Event: event, ActorUserID: actor(r), IPAddress: r.RemoteAddr, Success: true, Metadata: meta,
	})
}

type hostResponse struct {
	HostID       string  `json:"host_id"`
	HasCommand   bool    `json:"has_command"`
	Command      string  `json:"command,omitempty"`
	Persistent   bool    `json:"persistent"`
	TimeoutSec   int     `json:"timeout_s"`
	SetBy        string  `json:"set_by,omitempty"`
	UpdatedAt    *string `json:"updated_at,omitempty"`
	AgentVersion *string `json:"agent_version"`
	AgentCapable bool    `json:"agent_capable"`
	// RebootCapable: the agent understands the reboot_host message.
	RebootCapable bool    `json:"reboot_capable"`
	FriendlyName  string  `json:"friendly_name,omitempty"`
	KernelVersion *string `json:"kernel_version,omitempty"`
}

func buildHostResponse(hostID string, info *custompatch.HostInfo, cmd *custompatch.HostCmd) hostResponse {
	resp := hostResponse{HostID: hostID, TimeoutSec: custompatch.DefaultTimeoutSec}
	if info != nil {
		resp.AgentVersion = info.AgentVersion
		resp.AgentCapable = custompatch.IsCapableAgentVersion(info.AgentVersion)
		resp.RebootCapable = custompatch.CanRebootAgentVersion(info.AgentVersion)
		resp.FriendlyName = info.FriendlyName
		resp.KernelVersion = info.KernelVersion
	}
	if cmd != nil {
		resp.HasCommand = true
		resp.Command = cmd.Command
		resp.Persistent = cmd.Persistent
		resp.TimeoutSec = cmd.TimeoutSec
		resp.SetBy = cmd.SetBy
		t := cmd.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z")
		resp.UpdatedAt = &t
	}
	return resp
}

func (a *api) getHost(w http.ResponseWriter, r *http.Request) {
	hostID := chi.URLParam(r, "hostId")
	if !idPattern.MatchString(hostID) {
		writeErr(w, http.StatusBadRequest, "Invalid host id")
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
	cmd, err := custompatch.GetHostCmd(r.Context(), db, hostID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load command")
		return
	}
	writeJSON(w, http.StatusOK, buildHostResponse(hostID, info, cmd))
}

func (a *api) putHost(w http.ResponseWriter, r *http.Request) {
	hostID := chi.URLParam(r, "hostId")
	if !idPattern.MatchString(hostID) {
		writeErr(w, http.StatusBadRequest, "Invalid host id")
		return
	}
	var body struct {
		Command    string `json:"command"`
		Persistent bool   `json:"persistent"`
		TimeoutSec int    `json:"timeout_s"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	command, err := custompatch.ValidateCommand(body.Command)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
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
	cmd, err := custompatch.UpsertHostCmd(r.Context(), db, hostID, command, body.Persistent, body.TimeoutSec, actor(r))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to save command")
		return
	}
	a.record(r, custompatch.EventSet, hostID, "", command, map[string]any{"persistent": body.Persistent})
	writeJSON(w, http.StatusOK, buildHostResponse(hostID, info, cmd))
}

func (a *api) deleteHost(w http.ResponseWriter, r *http.Request) {
	hostID := chi.URLParam(r, "hostId")
	if !idPattern.MatchString(hostID) {
		writeErr(w, http.StatusBadRequest, "Invalid host id")
		return
	}
	db, ok := a.db(r)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "Custom patch extension unavailable")
		return
	}
	existed, err := custompatch.DeleteHostCmd(r.Context(), db, hostID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to delete command")
		return
	}
	if existed {
		a.record(r, custompatch.EventCleared, hostID, "", "", nil)
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": existed})
}

// listHosts answers GET /custom/patch-commands?host_ids=a,b,c with one entry per
// existing host: pending command plus agent capability.
func (a *api) listHosts(w http.ResponseWriter, r *http.Request) {
	raw := strings.Split(r.URL.Query().Get("host_ids"), ",")
	ids := make([]string, 0, len(raw))
	seen := map[string]struct{}{}
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if !idPattern.MatchString(id) {
			writeErr(w, http.StatusBadRequest, "Invalid host id")
			return
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 || len(ids) > maxBulkHosts {
		writeErr(w, http.StatusBadRequest, "host_ids must contain 1-500 ids")
		return
	}
	db, ok := a.db(r)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "Custom patch extension unavailable")
		return
	}
	infos, err := custompatch.ListHostInfos(r.Context(), db, ids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load hosts")
		return
	}
	cmds, err := custompatch.ListHostCmds(r.Context(), db, ids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load commands")
		return
	}
	items := make(map[string]hostResponse, len(infos))
	for id, info := range infos {
		items[id] = buildHostResponse(id, info, cmds[id])
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *api) getRun(w http.ResponseWriter, r *http.Request) {
	runID := chi.URLParam(r, "runId")
	if !idPattern.MatchString(runID) {
		writeErr(w, http.StatusBadRequest, "Invalid run id")
		return
	}
	db, ok := a.db(r)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "Custom patch extension unavailable")
		return
	}
	run, err := custompatch.GetRunCmd(r.Context(), db, runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load run command")
		return
	}
	if run == nil {
		writeJSON(w, http.StatusOK, map[string]any{"has_command": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"has_command": true,
		"status":      run.Status,
		"command":     run.Command,
		"timeout_s":   run.TimeoutSec,
		"sha256":      custompatch.SHA256Hex(run.Command),
		"set_by":      run.SetBy,
		"claimed_at":  run.ClaimedAt.UTC().Format("2006-01-02T15:04:05Z"),
		"host_id":     run.HostID,
	})
}

// rearm copies a finished run's command back as the host's pending one-shot
// command (only when the host has none pending).
func (a *api) rearm(w http.ResponseWriter, r *http.Request) {
	runID := chi.URLParam(r, "runId")
	if !idPattern.MatchString(runID) {
		writeErr(w, http.StatusBadRequest, "Invalid run id")
		return
	}
	db, ok := a.db(r)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "Custom patch extension unavailable")
		return
	}
	run, err := custompatch.GetRunCmd(r.Context(), db, runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load run command")
		return
	}
	if run == nil {
		writeErr(w, http.StatusNotFound, "No command recorded for this run")
		return
	}
	inserted, err := custompatch.InsertHostCmdIfAbsent(r.Context(), db, run.HostID, run.Command, false, run.TimeoutSec, actor(r))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to re-arm command")
		return
	}
	if !inserted {
		writeErr(w, http.StatusConflict, "This host already has a pending command")
		return
	}
	a.record(r, custompatch.EventRearmed, run.HostID, runID, run.Command, nil)
	writeJSON(w, http.StatusOK, map[string]any{"rearmed": true, "host_id": run.HostID})
}
