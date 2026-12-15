package store

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
)

type TokenTotals struct {
	Model            string `json:"model"`
	PromptTokens     int64  `json:"promptTokens"`
	CompletionTokens int64  `json:"completionTokens"`
	TotalTokens      int64  `json:"totalTokens"`
}

func eventTokenCount(value any) int64 {
	var count int64
	switch value := value.(type) {
	case int:
		count = int64(value)
	case int64:
		count = value
	case float64:
		if value >= 0 && value < 1e15 && value == float64(int64(value)) {
			count = int64(value)
		}
	}
	if count < 0 || count >= 1e15 {
		return 0
	}
	return count
}

func (m *MemoryStore) countTokensLocked(event EventRecord) {
	if event.RunID == "" || event.Type != string(events.TaskTokenUsage) {
		return
	}
	model, _ := event.Payload["model"].(string)
	if model == "" {
		model = "unknown"
	}
	totals := m.tokenTotals[model]
	totals.Model = model
	totals.PromptTokens += eventTokenCount(event.Payload["prompt_tokens"])
	totals.CompletionTokens += eventTokenCount(event.Payload["completion_tokens"])
	totals.TotalTokens += eventTokenCount(event.Payload["total_tokens"])
	m.tokenTotals[model] = totals
}

func (m *MemoryStore) ReadTokenTotals(ctx context.Context) ([]TokenTotals, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := make([]TokenTotals, 0, len(m.tokenTotals))
	for _, totals := range m.tokenTotals {
		result = append(result, totals)
	}
	slices.SortFunc(result, func(a, b TokenTotals) int { return cmp.Compare(a.Model, b.Model) })
	return result, nil
}

func (s *PostgresStore) ReadTokenTotals(ctx context.Context) (_ []TokenTotals, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, "SELECT model, prompt_tokens, completion_tokens, total_tokens FROM model_token_totals ORDER BY model")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []TokenTotals{}
	for rows.Next() {
		var totals TokenTotals
		if err := rows.Scan(&totals.Model, &totals.PromptTokens, &totals.CompletionTokens, &totals.TotalTokens); err != nil {
			return nil, err
		}
		result = append(result, totals)
	}
	return result, rows.Err()
}
