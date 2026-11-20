package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fakeUpdater(t *testing.T, gotAuth *string, runCode int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*gotAuth = r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/status":
			_, _ = w.Write([]byte(`{"plan":{"action":"full","target":"v2.2.0","running":"2.1.8-custom.3"},"job":{"status":"idle"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/run":
			w.WriteHeader(runCode)
			_, _ = w.Write([]byte(`{"started":true,"plan":{"action":"full","target":"v2.2.0"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
}

func TestUpdater_NotConfigured(t *testing.T) {
	_, do, _ := setupWith(t, &fakeAgents{connected: map[string]bool{}, sent: map[string][]any{}})
	code, body := do("GET", "/updater/status", "")
	if code != 200 || body["configured"] != false {
		t.Fatalf("status: %d %v", code, body)
	}
	if code, _ := do("POST", "/updater/run", ""); code != 503 {
		t.Fatalf("run must be 503 when not configured, got %d", code)
	}
}

func TestUpdater_StatusAndRunAreRelayedWithBearer(t *testing.T) {
	var auth string
	srv := fakeUpdater(t, &auth, 202)
	defer srv.Close()
	_, do, a := setupWith(t, &fakeAgents{connected: map[string]bool{}, sent: map[string][]any{}})
	a.updater = &updaterClient{baseURL: srv.URL, token: "secret-token", http: srv.Client()}

	code, body := do("GET", "/updater/status", "")
	if code != 200 || body["configured"] != true || body["reachable"] != true {
		t.Fatalf("status: %d %v", code, body)
	}
	if auth != "Bearer secret-token" {
		t.Fatalf("bearer not sent: %q", auth)
	}
	plan, _ := body["plan"].(map[string]any)
	if plan["target"] != "v2.2.0" {
		t.Fatalf("plan not relayed: %v", body)
	}

	code, body = do("POST", "/updater/run", "")
	if code != 202 || body["started"] != true {
		t.Fatalf("run: %d %v", code, body)
	}
}

func TestUpdater_ConflictAndUnreachable(t *testing.T) {
	var auth string
	srv := fakeUpdater(t, &auth, 409)
	_, do, a := setupWith(t, &fakeAgents{connected: map[string]bool{}, sent: map[string][]any{}})
	a.updater = &updaterClient{baseURL: srv.URL, token: "t", http: srv.Client()}
	if code, _ := do("POST", "/updater/run", ""); code != 409 {
		t.Fatalf("a busy updater must surface as 409, got %d", code)
	}
	srv.Close() // now unreachable
	code, body := do("GET", "/updater/status", "")
	if code != 200 || body["reachable"] != false {
		t.Fatalf("unreachable status: %d %v", code, body)
	}
	if code, _ := do("POST", "/updater/run", ""); code != 502 {
		t.Fatalf("unreachable run must be 502, got %d", code)
	}
}

func TestUpdater_EnvConfig(t *testing.T) {
	t.Setenv("CUSTOM_UPDATER_URL", "")
	t.Setenv("CUSTOM_UPDATER_TOKEN", "")
	if newUpdaterFromEnv() != nil {
		t.Fatal("must be nil without configuration")
	}
	t.Setenv("CUSTOM_UPDATER_URL", " http://10.0.0.1:8765/ ")
	t.Setenv("CUSTOM_UPDATER_TOKEN", "abc")
	c := newUpdaterFromEnv()
	if c == nil || !strings.HasSuffix(c.baseURL, ":8765") {
		t.Fatalf("config not read: %+v", c)
	}
}
