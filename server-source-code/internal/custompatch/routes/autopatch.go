package routes

import (
	"encoding/json"
	"net/http"

	"github.com/PatchMon/PatchMon/server-source-code/internal/custompatch"
	"github.com/PatchMon/PatchMon/server-source-code/internal/store"
	"github.com/go-chi/chi/v5"
)

// listAutoGroups handles GET /custom/autopatch/groups.
func (a *api) listAutoGroups(w http.ResponseWriter, r *http.Request) {
	db, ok := a.db(r)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "Database unavailable")
		return
	}
	groups, err := custompatch.ListAutoGroups(r.Context(), db)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to read auto-patch settings")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

type autoGroupBody struct {
	Enabled     bool `json:"enabled"`
	CooldownMin int  `json:"cooldown_min"`
	ExcludePVE  bool `json:"exclude_pve"`
}

// putAutoGroup handles PUT /custom/autopatch/groups/{groupId}.
func (a *api) putAutoGroup(w http.ResponseWriter, r *http.Request) {
	groupID := chi.URLParam(r, "groupId")
	if !idPattern.MatchString(groupID) {
		writeErr(w, http.StatusBadRequest, "Invalid group id")
		return
	}
	var body autoGroupBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	db, ok := a.db(r)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "Database unavailable")
		return
	}
	cooldown := custompatch.NormalizeCooldown(body.CooldownMin)
	err := custompatch.UpsertAutoGroup(r.Context(), db, groupID, body.Enabled, cooldown, body.ExcludePVE, actor(r))
	if err == custompatch.ErrNoSuchGroup {
		writeErr(w, http.StatusNotFound, "Host group not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to save auto-patch settings")
		return
	}
	_ = a.audit.Record(r.Context(), store.AuditEntry{
		Event: custompatch.EventAutoGroupSet, ActorUserID: actor(r), IPAddress: r.RemoteAddr, Success: true,
		Metadata: map[string]any{"group_id": groupID, "enabled": body.Enabled, "cooldown_min": cooldown, "exclude_pve": body.ExcludePVE},
	})
	groups, _ := custompatch.ListAutoGroups(r.Context(), db)
	for _, g := range groups {
		if g.GroupID == groupID {
			writeJSON(w, http.StatusOK, g)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"group_id": groupID})
}
