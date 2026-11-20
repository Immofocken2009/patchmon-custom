package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/PatchMon/PatchMon/server-source-code/internal/store"
)

// Event written when someone starts an update from the UI.
const EventUpdaterRun = "custom_updater.run_requested"

// updaterClient talks to the updater service that runs on the Docker host.
// The service takes no parameters: it decides what the next step is. The
// server only relays two calls, so a compromised PatchMon cannot make it run
// anything else.
type updaterClient struct {
	baseURL string
	token   string
	http    *http.Client
}

// newUpdaterFromEnv returns nil when the updater is not configured.
func newUpdaterFromEnv() *updaterClient {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("CUSTOM_UPDATER_URL")), "/")
	tok := strings.TrimSpace(os.Getenv("CUSTOM_UPDATER_TOKEN"))
	if base == "" || tok == "" {
		return nil
	}
	return &updaterClient{baseURL: base, token: tok, http: &http.Client{Timeout: 20 * time.Second}}
}

func (c *updaterClient) do(ctx context.Context, method, path string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(nil))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	return resp.StatusCode, b, err
}

func relay(w http.ResponseWriter, code int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

// updaterStatus handles GET /custom/updater/status.
func (a *api) updaterStatus(w http.ResponseWriter, r *http.Request) {
	if a.updater == nil {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false})
		return
	}
	code, body, err := a.updater.do(r.Context(), http.MethodGet, "/status")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"configured": true, "reachable": false, "error": "Updater service not reachable"})
		return
	}
	if code != http.StatusOK {
		writeJSON(w, http.StatusOK, map[string]any{"configured": true, "reachable": false, "error": "Updater service refused the request"})
		return
	}
	var st map[string]any
	if json.Unmarshal(body, &st) != nil {
		writeJSON(w, http.StatusOK, map[string]any{"configured": true, "reachable": false, "error": "Unexpected updater response"})
		return
	}
	st["configured"], st["reachable"] = true, true
	writeJSON(w, http.StatusOK, st)
}

// updaterRun handles POST /custom/updater/run. No request body is read.
func (a *api) updaterRun(w http.ResponseWriter, r *http.Request) {
	if a.updater == nil {
		writeErr(w, http.StatusServiceUnavailable, "Updater is not configured")
		return
	}
	code, body, err := a.updater.do(r.Context(), http.MethodPost, "/run")
	if err != nil {
		writeErr(w, http.StatusBadGateway, "Updater service not reachable")
		return
	}
	meta := map[string]any{"status": code}
	var resp struct {
		Plan struct {
			Action string `json:"action"`
			Target string `json:"target"`
		} `json:"plan"`
	}
	if json.Unmarshal(body, &resp) == nil {
		meta["action"], meta["target"] = resp.Plan.Action, resp.Plan.Target
	}
	_ = a.audit.Record(r.Context(), store.AuditEntry{
		Event: EventUpdaterRun, ActorUserID: actor(r), IPAddress: r.RemoteAddr,
		Success: code == http.StatusAccepted, Metadata: meta,
	})
	relay(w, code, body)
}
