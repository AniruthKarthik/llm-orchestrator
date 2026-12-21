package executor

import (
	"context"
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type executorBudgetHook struct {
	executor *Executor
	actor    string
}

var errModelUsageAccounting = errors.New("model usage accounting failed")

func (e *Executor) Alerts() *observer.AlertTracker {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.alerts
}

func (e *Executor) Tracer() observer.TracingProvider {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.tracer
}

func (e *Executor) SetModelPricing(rates map[string]observer.ModelRate) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.modelPricing = rates
}

func (e *Executor) ModelPricing() map[string]observer.ModelRate {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.modelPricing
}

func (e *Executor) textModelRate(provider, model string) (observer.ModelRate, bool) {
	rate, found := e.ModelPricing()[provider+"/"+model]
	return rate, found && !rate.ImageOnly
}

func estimateRequestTokens(req providers.GenerateRequest) (int64, int64) {
	var chars int64
	for _, msg := range req.Messages {
		chars += int64(len(msg.Content))
	}
	inTokens := max(int64(1), (chars+3)/4)
	outTokens := int64(req.MaxTokens)
	if outTokens <= 0 {
		outTokens = 512
	}
	return inTokens, outTokens
}

func computeMicros(inTokens, outTokens int64, rate observer.ModelRate) int64 {
	usd := (float64(inTokens)*rate.InputUSDPerMillion + float64(outTokens)*rate.OutputUSDPerMillion) / 1_000_000
	return int64(math.Ceil(usd * 1_000_000))
}

func (h executorBudgetHook) Reserve(ctx context.Context, provider, model string, task *core.Task, req providers.GenerateRequest) (string, error) {
	if task.RunID == "" {
		return "", nil
	}
	rate, priced := h.executor.textModelRate(provider, model)
	saved, err := h.reserveText(ctx, task, provider, req, rate, priced)
	return saved.ID, err
}

func (h executorBudgetHook) reserveText(ctx context.Context, task *core.Task, provider string, req providers.GenerateRequest, rate observer.ModelRate, priced bool) (store.UsageReservation, error) {
	inTokens, outTokens := estimateRequestTokens(req)
	var reservedMicros int64
	if priced {
		reservedMicros = computeMicros(inTokens, outTokens, rate)
	}
	return h.reserve(ctx, task, provider, req.Model, store.UsageReservation{
		ReservedTokens:    inTokens + outTokens,
		ReservedUSDMicros: reservedMicros,
		Priced:            priced,
		RetainOnFailure:   true,
	})
}

func (h executorBudgetHook) reserve(ctx context.Context, task *core.Task, provider, model string, res store.UsageReservation) (store.UsageReservation, error) {
	res.ID, res.RunID, res.WorkflowID, res.TaskID = "usage-"+core.NewID(), task.RunID, task.WorkflowID, task.ID
	saved, err := h.executor.store.ReserveUsage(ctx, res)
	if err != nil {
		h.executor.recordBudgetAlert(ctx, task.WorkflowID, task.RunID, task.ID, h.actor, provider, model, task.Attempt, err.Error())
	}
	return saved, err
}

func providerRequestRejected(err error) bool {
	var failure *providers.GenerationFailure
	var response *providers.ResponseError
	return (errors.As(err, &failure) && failure.Kind == providers.FailureConfiguration) ||
		(errors.As(err, &response) && response.Status >= http.StatusBadRequest && response.Status < http.StatusInternalServerError && response.Status != http.StatusRequestTimeout)
}

func usageTokens(usage providers.TokenUsage) (input, output, total int64) {
	input, output = int64(max(0, usage.PromptTokens)), int64(max(0, usage.CompletionTokens))
	return input, output, max(int64(usage.TotalTokens), input+output)
}

func (h executorBudgetHook) finishProviderUsage(ctx context.Context, reservation store.UsageReservation, tokens, micros int64, callErr error) error {
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	if providerRequestRejected(callErr) {
		return h.executor.store.ReleaseUsage(persist, reservation.ID)
	}
	if tokens <= 0 {
		tokens, micros = reservation.ReservedTokens, reservation.ReservedUSDMicros
	}
	return h.executor.store.SettleUsage(persist, reservation.ID, tokens, micros, reservation.Priced)
}

func (h executorBudgetHook) Settle(ctx context.Context, reservationID, provider, model string, usage providers.TokenUsage) {
	inTokens := int64(max(0, usage.PromptTokens))
	outTokens := int64(max(0, usage.CompletionTokens))
	total := int64(max(0, usage.TotalTokens))
	if total == 0 {
		total = inTokens + outTokens
	}
	rate, priced := h.executor.textModelRate(provider, model)
	var micros int64
	if priced {
		micros = computeMicros(inTokens, outTokens, rate)
	}
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	_ = h.executor.store.SettleUsage(persist, reservationID, total, micros, priced)
}

func (h executorBudgetHook) Release(ctx context.Context, reservationID string) {
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	_ = h.executor.store.ReleaseUsage(persist, reservationID)
}

func (e *Executor) recordBudgetAlert(ctx context.Context, wfID, runID, taskID, actor, provider, model string, attempt int, reason string) {
	now := time.Now().UTC()
	if alerts := e.Alerts(); alerts != nil {
		alerts.RecordBudgetExhausted(reason, now)
	}
	payload := map[string]any{
		"workspace_id": e.store.WorkspaceID(),
		"error":        observer.RedactString(reason),
		"attempt":      attempt,
	}
	if actor != "" {
		payload["actor"] = actor
	}
	if provider != "" {
		payload["provider"] = provider
	}
	if model != "" {
		payload["model"] = model
	}
	ev := events.NewEvent(events.BudgetExhausted, wfID, taskID, payload)
	ev.ID, ev.RunID, ev.Timestamp = core.NewID(), runID, now
	e.publishEvent(ctx, ev)
}
