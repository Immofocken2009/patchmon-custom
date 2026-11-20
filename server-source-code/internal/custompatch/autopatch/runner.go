// Package autopatch patches hosts automatically as soon as their agent reports
// updates, for host groups that enabled it (custom extension, not upstream).
//
// It runs as a small background loop inside the server. Runs are created with
// the same store calls and queue task the manual "Patch all" button uses, so
// patch policies (delay / fixed time), the one-active-run-per-host rule, the
// custom root command and the live run view all behave exactly as for a manual
// run. Nothing here changes upstream tables.
package autopatch

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/PatchMon/PatchMon/server-source-code/internal/config"
	"github.com/PatchMon/PatchMon/server-source-code/internal/custompatch"
	"github.com/PatchMon/PatchMon/server-source-code/internal/database"
	"github.com/PatchMon/PatchMon/server-source-code/internal/db"
	"github.com/PatchMon/PatchMon/server-source-code/internal/queue"
	"github.com/PatchMon/PatchMon/server-source-code/internal/store"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
)

const (
	// Interval between scans. Updates are reported by agents at their own
	// interval, so a minute is "immediately" for practical purposes.
	DefaultInterval = time.Minute
	// Startup grace so agents can reconnect after a server restart.
	startupDelay = 90 * time.Second
	// At most this many runs are created per scan; the rest follow next minute.
	maxPerTick = 5

	jobIDPrefix = "patch-run-"
)

// RunStore is the part of store.PatchRunsStore used here.
type RunStore interface {
	CreateRun(ctx context.Context, id, hostID, jobID, patchType string, packageName *string, packageNames []string, triggeredByUserID *string, dryRun bool, scheduledAt *time.Time, policyID, policyName *string, policySnapshot []byte, opts *store.CreateRunOpts) (string, error)
	Cancel(ctx context.Context, id, errorMessage string) (int64, error)
}

// PolicyResolver is the part of store.PatchPoliciesStore used here.
type PolicyResolver interface {
	ResolveEffectivePolicy(ctx context.Context, hostID string) (*db.PatchPolicy, error)
	ComputeRunAtWithMeta(policy *db.PatchPolicy, orgTimezone string) (time.Time, store.ScheduleMeta)
}

// Enqueuer is the part of *asynq.Client used here.
type Enqueuer interface {
	Enqueue(task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error)
}

// Connections reports which agents have a live websocket.
type Connections interface {
	IsConnected(apiID string) bool
}

// Auditor writes audit entries.
type Auditor interface {
	Record(ctx context.Context, e store.AuditEntry) error
}

// Runner creates the automatic patch runs.
type Runner struct {
	DB       database.DBProvider
	Runs     RunStore
	Policies PolicyResolver
	Queue    Enqueuer
	Agents   Connections
	Audit    Auditor
	Settings *store.SettingsStore
	Cfg      *config.Config
	Log      *slog.Logger
	Interval time.Duration
}

// Start runs the loop until ctx is cancelled. Safe to call once from NewRouter.
func Start(ctx context.Context, r *Runner) {
	if r == nil || r.DB == nil || r.Runs == nil || r.Queue == nil {
		return
	}
	if r.Log == nil {
		r.Log = slog.Default()
	}
	iv := r.Interval
	if iv <= 0 {
		iv = DefaultInterval
	}
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(startupDelay):
		}
		t := time.NewTicker(iv)
		defer t.Stop()
		for {
			if _, err := r.Tick(ctx); err != nil && ctx.Err() == nil {
				r.Log.Warn("custom autopatch: scan failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// Tick performs one scan and returns the number of runs created.
func (r *Runner) Tick(ctx context.Context) (int, error) {
	d := r.DB.DB(ctx)
	if d == nil {
		return 0, nil
	}
	if err := custompatch.EnsureSchema(ctx, d); err != nil {
		return 0, err
	}
	// Fetch a few more than we will use: offline hosts are skipped below.
	cands, err := custompatch.AutoCandidates(ctx, d, maxPerTick*8)
	if err != nil {
		return 0, err
	}
	created := 0
	for _, c := range cands {
		if created >= maxPerTick {
			break
		}
		if r.Agents != nil && !r.Agents.IsConnected(c.ApiID) {
			continue // offline: stays a candidate, tried again next scan
		}
		ok, err := r.trigger(ctx, d, c)
		if err != nil {
			r.Log.Warn("custom autopatch: could not create run", "host_id", c.HostID, "error", err)
			continue
		}
		if ok {
			created++
		}
	}
	return created, nil
}

func (r *Runner) orgTimezone(ctx context.Context) string {
	if r.Settings == nil {
		return config.ResolveTimezone(nil, r.Cfg)
	}
	s, err := r.Settings.GetFirst(ctx)
	if err != nil || s == nil {
		return config.ResolveTimezone(nil, r.Cfg)
	}
	return config.ResolveTimezone(s.Timezone, r.Cfg)
}

// trigger mirrors the patch_all path of the upstream Trigger handler.
func (r *Runner) trigger(ctx context.Context, d *database.DB, c custompatch.AutoCandidate) (bool, error) {
	policy, _ := r.Policies.ResolveEffectivePolicy(ctx, c.HostID)
	runAt, meta := r.Policies.ComputeRunAtWithMeta(policy, r.orgTimezone(ctx))
	delay := time.Until(runAt)
	if delay < 0 {
		delay = 0
	}
	var scheduledAt *time.Time
	if delay > 0 {
		scheduledAt = &runAt
	}

	var policyID, policyName *string
	var snapshot []byte
	if policy != nil {
		policyID = &policy.ID
		n := policy.Name
		policyName = &n
		snap := map[string]interface{}{
			"name":             policy.Name,
			"patch_delay_type": policy.PatchDelayType,
			"delay_minutes":    policy.DelayMinutes,
			"fixed_time_utc":   policy.FixedTimeUtc,
			"timezone":         policy.Timezone,
		}
		if policy.PatchDelayType == "fixed_time" {
			snap["schedule_timezone"] = meta.Timezone
		}
		snapshot, _ = json.Marshal(snap)
	} else {
		snapshot, _ = json.Marshal(map[string]interface{}{"patch_delay_type": "immediate"})
	}

	runID := uuid.New().String()
	jobID := jobIDPrefix + runID
	_, err := r.Runs.CreateRun(ctx, runID, c.HostID, jobID, "patch_all", nil, nil, nil, false, scheduledAt, policyID, policyName, snapshot, nil)
	if errors.Is(err, store.ErrHostHasActivePatchRun) {
		return false, nil // a run is already active or scheduled: nothing to do
	}
	if err != nil {
		return false, err
	}

	task, err := queue.NewRunPatchTask(queue.RunPatchPayload{
		HostID:     c.HostID,
		ApiID:      c.ApiID,
		PatchRunID: runID,
		PatchType:  "patch_all",
	})
	if err == nil {
		opts := []asynq.Option{}
		if delay > 0 {
			opts = append(opts, asynq.ProcessIn(delay))
		}
		_, err = r.Queue.Enqueue(task, opts...)
	}
	if err != nil {
		// Never leave a committed run behind that would block the host.
		_, _ = r.Runs.Cancel(context.WithoutCancel(ctx), runID, "Failed to queue patch run")
		return false, err
	}

	// Remember the attempt even if the audit write fails: this is what stops loops.
	if err := custompatch.RecordAutoRun(ctx, d, c, runID); err != nil {
		r.Log.Error("custom autopatch: could not record run", "run_id", runID, "error", err)
	}
	if r.Audit != nil {
		_ = r.Audit.Record(ctx, store.AuditEntry{
			Event:   custompatch.EventAutoRun,
			Success: true,
			Metadata: map[string]any{
				"host_id": c.HostID, "patch_run_id": runID, "group_id": c.GroupID, "pending_updates": c.Pending,
			},
		})
	}
	r.Log.Info("custom autopatch: patch run created", "host", c.FriendlyName, "run_id", runID, "pending", c.Pending, "delay", delay.Round(time.Second).String())
	return true, nil
}

// StartDefault wires a Runner from the router's stores and starts it. One line
// in router.go calls this.
func StartDefault(ctx context.Context, dbp database.DBProvider, runs RunStore, policies PolicyResolver, settings *store.SettingsStore, cfg *config.Config, q Enqueuer, agents Connections, audit Auditor, log *slog.Logger) {
	Start(ctx, &Runner{DB: dbp, Runs: runs, Policies: policies, Settings: settings, Cfg: cfg, Queue: q, Agents: agents, Audit: audit, Log: log})
}
