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

type fakeAgents struct {
	connected map[string]bool
	sent      map[string][]any
	failSend  bool
}

func (f *fakeAgents) IsConnected(apiID string) bool { return f.connected[apiID] }
func (f *fakeAgents) SendJSON(apiID string, v any) error {
	if f.failSend {
		return context.DeadlineExceeded
	}
	f.sent[apiID] = append(f.sent[apiID], v)
	return nil
}

func setup(t *testing.T) (http.Handler, func(method, path, body string) (int, map[string]any)) {
	t.Helper()
	h, do, _ := setupWith(t, &fakeAgents{connected: map[string]bool{}, sent: map[string][]any{}})
	return h, do
}

func setupWith(t *testing.T, agents *fakeAgents) (http.Handler, func(method, path, body string) (int, map[string]any), *api) {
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
		`DELETE FROM patch_runs WHERE id IN ('pr-active')`,
		`DELETE FROM hosts WHERE id IN ('h1','h2','h3','h4')`,
		`INSERT INTO hosts (id, friendly_name, os_type, os_version, updated_at, api_id, api_key, agent_version)
		 VALUES ('h1','h1','linux','x',now(),'api1','key1','2.1.9-custom.1'), ('h2','h2','linux','x',now(),'api2','key2','2.1.8'),
		        ('h3','h3','linux','x',now(),'api3','key3','2.1.9-custom.2'), ('h4','h4','linux','x',now(),'api4','key4','2.1.9-custom.2')`,
		`INSERT INTO patch_runs (id, host_id, job_id, patch_type, status) VALUES ('pr-active','h4','j1','patch_all','running')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	a := &api{dbp: db, audit: store.NewAuditLogsStore(db), reboots: &rebootGuard{}}
	if agents != nil {
		a.agents = agents
	}
	r := chi.NewRouter()
	r.Post("/hosts/{hostId}/reboot", a.rebootHost)
	r.Get("/hosts/{hostId}/patch-command", a.getHost)
	r.Put("/hosts/{hostId}/patch-command", a.putHost)
	r.Delete("/hosts/{hostId}/patch-command", a.deleteHost)
	r.Get("/patch-commands", a.listHosts)
	r.Get("/updater/status", a.updaterStatus)
	r.Post("/updater/run", a.updaterRun)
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
	return r, do, a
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

func TestRoutes_RebootRefusals(t *testing.T) {
	agents := &fakeAgents{connected: map[string]bool{"api3": true, "api4": true}, sent: map[string][]any{}}
	_, do, _ := setupWith(t, agents)

	if code, _ := do("POST", "/hosts/ghost/reboot", ""); code != 404 {
		t.Errorf("unknown host: %d", code)
	}
	if code, _ := do("POST", "/hosts/bad%20id/reboot", ""); code != 400 {
		t.Errorf("bad id: %d", code)
	}
	// stock agent and custom.1 cannot reboot
	for _, h := range []string{"h1", "h2"} {
		if code, out := do("POST", "/hosts/"+h+"/reboot", ""); code != 409 || !strings.Contains(out["error"].(string), "too old") {
			t.Errorf("%s: %d %v", h, code, out)
		}
	}
	// capable but offline
	agents.connected["api3"] = false
	if code, out := do("POST", "/hosts/h3/reboot", ""); code != 409 || !strings.Contains(out["error"].(string), "offline") {
		t.Errorf("offline: %d %v", code, out)
	}
	// capable and online but a patch run is active
	if code, out := do("POST", "/hosts/h4/reboot", ""); code != 409 || !strings.Contains(out["error"].(string), "patch run") {
		t.Errorf("active run: %d %v", code, out)
	}
	if len(agents.sent) != 0 {
		t.Errorf("nothing must be sent on refusals: %v", agents.sent)
	}
}

func TestRoutes_RebootSendsMessageOnceAndAudits(t *testing.T) {
	agents := &fakeAgents{connected: map[string]bool{"api3": true}, sent: map[string][]any{}}
	_, do, a := setupWith(t, agents)

	code, out := do("POST", "/hosts/h3/reboot", "")
	if code != 202 || out["requested"] != true {
		t.Fatalf("reboot: %d %v", code, out)
	}
	msgs := agents.sent["api3"]
	if len(msgs) != 1 {
		t.Fatalf("expected exactly one message, got %v", msgs)
	}
	m, _ := msgs[0].(map[string]any)
	if m["type"] != "reboot_host" || m["delay_s"] != rebootDelaySec {
		t.Fatalf("unexpected message: %v", m)
	}
	// second click inside the cooldown is refused and sends nothing
	if code, _ = do("POST", "/hosts/h3/reboot", ""); code != 429 || len(agents.sent["api3"]) != 1 {
		t.Errorf("cooldown: %d sent=%d", code, len(agents.sent["api3"]))
	}
	// audit entry written
	db := a.dbp.DB(context.Background())
	var n int
	if err := db.RawQueryRow(context.Background(), `SELECT count(*) FROM audit_logs WHERE event = $1`, custompatch.EventReboot).Scan(&n); err != nil || n < 1 {
		t.Errorf("audit rows: %d err=%v", n, err)
	}
}

func TestRoutes_RebootSendFailureAndNoRegistry(t *testing.T) {
	agents := &fakeAgents{connected: map[string]bool{"api3": true}, sent: map[string][]any{}, failSend: true}
	_, do, _ := setupWith(t, agents)
	if code, _ := do("POST", "/hosts/h3/reboot", ""); code != 502 {
		t.Errorf("send failure: %d", code)
	}
	_, do2, _ := setupWith(t, nil)
	if code, _ := do2("POST", "/hosts/h3/reboot", ""); code != 503 {
		t.Errorf("no registry: %d", code)
	}
}

func TestRoutes_HostResponseCarriesRebootCapability(t *testing.T) {
	_, do := setup(t)
	if _, out := do("GET", "/hosts/h3/patch-command", ""); out["reboot_capable"] != true || out["friendly_name"] != "h3" {
		t.Errorf("h3: %v", out)
	}
	if _, out := do("GET", "/hosts/h1/patch-command", ""); out["reboot_capable"] != false || out["agent_capable"] != true {
		t.Errorf("h1: %v", out)
	}
}
