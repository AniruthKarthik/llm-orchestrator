package executor

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type goalTokenBudget struct {
	mu       sync.Mutex
	limit    int64
	used     int64
	reserved int64
}

func (b *goalTokenBudget) reserve(req *providers.GenerateRequest) (int64, error) {
	if b == nil {
		return 0, nil
	}

	// Use the same conservative byte and image allowances as prompt assembly.
	input := int64(32)
	for _, msg := range req.Messages {
		input += int64(len(msg.Content) + len(msg.Images)*2048)
		if len(msg.ToolCalls) != 0 {
			calls, err := json.Marshal(msg.ToolCalls)
			if err != nil {
				return 0, fmt.Errorf("estimate tool call context: %w", err)
			}
			input += int64(len(calls))
		}
	}
	if len(req.Tools) != 0 {
		tools, err := json.Marshal(req.Tools)
		if err != nil {
			return 0, fmt.Errorf("estimate tool definitions: %w", err)
		}
		input += int64(len(tools))
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	available := b.limit - b.used - b.reserved - input
	if available < 1 {
		return 0, fmt.Errorf("%w: goal maxTokens has no remaining generation allowance", store.ErrBudgetExhausted)
	}
	output := int64(req.MaxTokens)
	if output <= 0 {
		output = 512
	}
	output = min(output, available)
	req.MaxTokens = int(output)
	reserved := input + output
	b.reserved += reserved
	return reserved, nil
}

func (b *goalTokenBudget) finish(reserved, actual int64, blockNewCalls bool) error {
	if b == nil || (reserved == 0 && !blockNewCalls) {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reserved -= reserved
	if actual > b.limit-b.used {
		// Subsequent dispatches must fail even if another reservation is released.
		b.used = b.limit
		return fmt.Errorf("%w: provider-reported usage exceeded goal maxTokens", store.ErrBudgetExhausted)
	}
	if blockNewCalls {
		b.used = b.limit
	} else {
		b.used += actual
	}
	return nil
}
