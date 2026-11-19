package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/PatchMon/PatchMon/server-source-code/internal/custompatch"
	"github.com/PatchMon/PatchMon/server-source-code/internal/middleware"
	"github.com/PatchMon/PatchMon/server-source-code/internal/pgtest"
	"github.com/PatchMon/PatchMon/server-source-code/internal/store"
	"github.com/go-chi/chi/v5"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func setup(t *testing.T) (http.Handler, func(method, path, body string) (int, map[string]any)) {
	t.Helper()
	db := pgtest.Open(t)
	custompatch.SetDefaultDB(db)
	ctx := context.Background()
	if err := custompatch.EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DELETE FROM custom_pm_host_patch_cmd`,
		`DELETE FROM custom_pm_run_patch_cmd`,
		`DELETE FROM hosts WHERE id IN ('h1','h2')`,
		`INSERT INTO hosts (id, friendly_name, os_type, os_version, updated_at, api_id, api_key, agent_version)
		 VALUES ('h1','h1','linux','x',now(),'api1','key1','2.1.9-custom.1'), ('h2','h2','linux','x',now(),'api2','key2','2.1.8')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	a := &api{dbp: db, audit: store.NewAuditLogsStore(db)}
	r := chi.NewRouter()
	r.Get("/hosts/{hostId}/patch-command", a.getHost)
	r.Put("/hosts/{hostId}/patch-command", a.putHost)
	r.Delete("/hosts/{hostId}/patch-command", a.deleteHost)
	r.Get("/patch-commands", a.listHosts)
	r.Get("/patching/runs/{runId}/command", a.getRun)
	r.Post("/patching/runs/{runId}/command/rearm", a.rearm)
	do := func(method, path, body string) (int, map[string]any) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, ""))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	return r, do
}

func TestRoutes_HostCommandLifecycle(t *testing.T) {
	_, do := setup(t)

	if code, _ := do("PUT", "/hosts/h1/patch-command", `{"command":"  "}`); code != 400 {
		t.Errorf("blank command: %d", code)
	}
	if code, _ := do("PUT", "/hosts/nope/patch-command", `{"command":"echo hi"}`); code != 404 {
		t.Errorf("unknown host: %d", code)
	}
	if code, _ := do("PUT", "/hosts/bad%20id/patch-command", `{"command":"echo hi"}`); code != 400 {
		t.Errorf("bad id: %d", code)
	}
	code, out := do("PUT", "/hosts/h1/patch-command", `{"command":"echo hi","persistent":true,"timeout_s":30}`)
	if code != 200 || out["has_command"] != true || out["persistent"] != true || out["timeout_s"].(float64) != 60 || out["agent_capable"] != true {
		t.Fatalf("put: %d %v", code, out)
	}
	code, out = do("GET", "/hosts/h2/patch-command", "")
	if code != 200 || out["has_command"] != false || out["agent_capable"] != false {
		t.Fatalf("get stock host: %d %v", code, out)
	}
	code, out = do("GET", "/patch-commands?host_ids=h1,h2,ghost", "")
	items, _ := out["items"].(map[string]any)
	if code != 200 || len(items) != 2 {
		t.Fatalf("list: %d %v", code, out)
	}
	if code, out = do("DELETE", "/hosts/h1/patch-command", ""); code != 200 || out["deleted"] != true {
		t.Fatalf("delete: %d %v", code, out)
	}
	if code, _ = do("GET", "/patch-commands", ""); code != 400 {
		t.Errorf("missing ids: %d", code)
	}
}

func TestRoutes_RunCommandAndRearm(t *testing.T) {
	_, do := setup(t)
	do("PUT", "/hosts/h1/patch-command", `{"command":"echo once"}`)
	m := map[string]interface{}{}
	custompatch.DecorateRunPatch(context.Background(), m, custompatch.DispatchParams{HostID: "h1", RunID: "run1"}, nil)
	if m[custompatch.MessageField] == nil {
		t.Fatal("expected claim")
	}
	code, out := do("GET", "/patching/runs/run1/command", "")
	if code != 200 || out["status"] != custompatch.StatusClaimed || out["command"] != "echo once" {
		t.Fatalf("run command: %d %v", code, out)
	}
	if code, out = do("POST", "/patching/runs/run1/command/rearm", ""); code != 200 {
		t.Fatalf("rearm: %d %v", code, out)
	}
	if code, _ = do("POST", "/patching/runs/run1/command/rearm", ""); code != 409 {
		t.Errorf("second rearm must conflict: %d", code)
	}
	if code, _ = do("POST", "/patching/runs/ghost/command/rearm", ""); code != 404 {
		t.Errorf("rearm unknown run: %d", code)
	}
	if code, out = do("GET", "/patching/runs/zzz/command", ""); code != 200 || out["has_command"] != false {
		t.Errorf("no command run: %d %v", code, out)
	}
}
