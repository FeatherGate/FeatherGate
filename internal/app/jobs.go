package app

import (
	"context"
	"encoding/json"
	"time"
)

func (s *Server) RunJobs(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	s.runDueJobs(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runDueJobs(ctx)
		}
	}
}
func (s *Server) runDueJobs(ctx context.Context) {
	now := time.Now().In(s.store.shanghai)
	healthCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := s.store.refreshRouteHealth(healthCtx, now)
	cancel()
	if err != nil && ctx.Err() == nil {
		s.logf("automatic route health refresh failed: %v", err)
	}
	day := now.Format("2006-01-02")
	if now.Hour() > 4 || (now.Hour() == 4 && now.Minute() >= 0) {
		last, _ := s.store.LastMaintenance(ctx, "automatic_sync_day")
		if last != day {
			result := s.syncAll(ctx, "automatic")
			_ = s.store.SetMaintenance(context.WithoutCancel(ctx), "automatic_sync_day", day)
			_ = s.store.SetMaintenance(context.WithoutCancel(ctx), "last_automatic_sync", time.Now().UTC().Format(time.RFC3339))
			s.logf("automatic provider sync completed: success=%v total=%v", result["success"], result["total"])
			s.scheduleSyncRetry(ctx, day, 0, result)
		} else {
			s.retryFailedSync(ctx, day)
		}
	}
	if now.Hour() > 4 || (now.Hour() == 4 && now.Minute() >= 10) {
		last, _ := s.store.LastMaintenance(ctx, "cleanup_day")
		if last != day {
			result, err := s.store.CleanupRetention(ctx)
			if err == nil {
				_ = s.store.Checkpoint(ctx)
				_ = s.store.SetMaintenance(context.WithoutCancel(ctx), "cleanup_day", day)
				s.logf("automatic retention cleanup completed: %v", result)
			} else {
				s.logf("automatic retention cleanup failed: %v", err)
			}
		}
	}
	if err == nil && ctx.Err() == nil {
		if probeErr := s.runHealthProbe(ctx, time.Now()); probeErr != nil && ctx.Err() == nil {
			s.logf("automatic route verification failed: %v", probeErr)
		}
	}
}

// A failed automatic sync is retried a few times the same day, for the failed
// providers only, instead of staying broken until tomorrow's run.
const (
	syncRetryInterval = time.Hour
	syncRetryLimit    = 3
	syncRetryStateKey = "automatic_sync_retry"
)

type syncRetryState struct {
	Day      string    `json:"day"`
	Attempts int       `json:"attempts"`
	NextAt   time.Time `json:"next_at"` // zero: nothing left to retry today
}

func (s *Server) scheduleSyncRetry(ctx context.Context, day string, attempts int, result map[string]any) {
	state := syncRetryState{Day: day, Attempts: attempts}
	if ok, _ := result["ok"].(bool); !ok && attempts < syncRetryLimit {
		state.NextAt = time.Now().Add(syncRetryInterval).UTC()
	}
	encoded, _ := json.Marshal(state)
	_ = s.store.SetMaintenance(context.WithoutCancel(ctx), syncRetryStateKey, string(encoded))
}

func (s *Server) retryFailedSync(ctx context.Context, day string) {
	raw, err := s.store.LastMaintenance(ctx, syncRetryStateKey)
	var state syncRetryState
	if err != nil || json.Unmarshal([]byte(raw), &state) != nil || state.Day != day || state.NextAt.IsZero() || time.Now().Before(state.NextAt) {
		return
	}
	result := s.syncProviders(ctx, "automatic", true)
	s.logf("automatic provider sync retry %d completed: success=%v total=%v", state.Attempts+1, result["success"], result["total"])
	s.scheduleSyncRetry(ctx, day, state.Attempts+1, result)
}
