package observer

import (
	"sort"
	"sync"
	"time"
)

const (
	AlertProviderRateSpike = "provider_rate_spike"
	AlertStuckRun          = "stuck_run"
	AlertDroppedLiveEvents = "dropped_live_events"
	AlertBudgetExhausted   = "budget_exhausted"
	AlertUncertainActions  = "uncertain_actions"
	AlertUnpricedUsage     = "unpriced_usage"
)

type Alert struct {
	Code      string    `json:"code"`
	Severity  string    `json:"severity"` // "info", "warning", "critical"
	Message   string    `json:"message"`
	Count     int       `json:"count"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// AlertTracker aggregates rolling-window operational signals for one workspace.
type AlertTracker struct {
	mu                sync.Mutex
	rateWindow        time.Duration
	rateThreshold     int
	rateEvents        []time.Time
	stuckRuns         int
	stuckLastAt       time.Time
	stuckMessage      string
	budgetExhaustions int
	budgetLastAt      time.Time
	budgetMessage     string
}

func NewAlertTracker(rateWindow time.Duration, rateThreshold int) *AlertTracker {
	if rateWindow <= 0 {
		rateWindow = time.Minute
	}
	if rateThreshold <= 0 {
		rateThreshold = 3
	}
	return &AlertTracker{
		rateWindow:    rateWindow,
		rateThreshold: rateThreshold,
	}
}

func (a *AlertTracker) RecordRateLimit(at time.Time) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneRateLocked(at)
	a.rateEvents = append(a.rateEvents, at)
}

func (a *AlertTracker) RecordStuckRun(workflowID, runID string, at time.Time) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stuckRuns++
	a.stuckLastAt = at
	if runID != "" {
		a.stuckMessage = "overdue execution detected: " + workflowID + " (" + runID + ")"
	} else {
		a.stuckMessage = "overdue workflow detected: " + workflowID
	}
}

func (a *AlertTracker) RecordBudgetExhausted(reason string, at time.Time) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.budgetExhaustions++
	a.budgetLastAt = at
	a.budgetMessage = RedactString(reason)
}

func (a *AlertTracker) pruneRateLocked(now time.Time) {
	cutoff := now.Add(-a.rateWindow)
	kept := a.rateEvents[:0]
	for _, ts := range a.rateEvents {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	a.rateEvents = kept
}

func (a *AlertTracker) Snapshot(now time.Time, droppedEvents uint64, uncertainActions, unpricedCalls int) []Alert {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	alerts := []Alert{}
	a.mu.Lock()
	a.pruneRateLocked(now)
	if len(a.rateEvents) >= a.rateThreshold {
		alerts = append(alerts, Alert{
			Code:      AlertProviderRateSpike,
			Severity:  "warning",
			Message:   "provider rate-limit spike detected in recent window",
			Count:     len(a.rateEvents),
			UpdatedAt: a.rateEvents[len(a.rateEvents)-1],
		})
	}
	if a.stuckRuns > 0 {
		alerts = append(alerts, Alert{
			Code:      AlertStuckRun,
			Severity:  "critical",
			Message:   a.stuckMessage,
			Count:     a.stuckRuns,
			UpdatedAt: a.stuckLastAt,
		})
	}
	if a.budgetExhaustions > 0 {
		alerts = append(alerts, Alert{
			Code:      AlertBudgetExhausted,
			Severity:  "critical",
			Message:   a.budgetMessage,
			Count:     a.budgetExhaustions,
			UpdatedAt: a.budgetLastAt,
		})
	}
	a.mu.Unlock()
	if droppedEvents > 0 {
		alerts = append(alerts, Alert{
			Code:      AlertDroppedLiveEvents,
			Severity:  "warning",
			Message:   "live event buffer overflowed; catch up via GET /api/v1/events?cursor=...",
			Count:     int(droppedEvents),
			UpdatedAt: now,
		})
	}
	if uncertainActions > 0 {
		alerts = append(alerts, Alert{
			Code:      AlertUncertainActions,
			Severity:  "warning",
			Message:   "uncertain side-effect actions require reconciliation or review",
			Count:     uncertainActions,
			UpdatedAt: now,
		})
	}
	if unpricedCalls > 0 {
		alerts = append(alerts, Alert{
			Code:      AlertUnpricedUsage,
			Severity:  "info",
			Message:   "model usage recorded without explicit pricing rates",
			Count:     unpricedCalls,
			UpdatedAt: now,
		})
	}
	sort.Slice(alerts, func(i, j int) bool { return alerts[i].Code < alerts[j].Code })
	return alerts
}

