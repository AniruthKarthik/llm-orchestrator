package openai

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func (p *OpenAIProvider) Generate(
	ctx context.Context,
	request providers.GenerateRequest,
) (*providers.GenerateResponse, error) {

	body := mapGenerateRequest(request)

	resp, err := p.client.Post(
		ctx,
		"/chat/completions",
		nil,
		body,
	)

	if err != nil {
		return nil, providers.RequestFailure(ctx, fmt.Errorf("openai request failed: %w", err))
	}

	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, providers.GenerationError(p.Name(), resp)
	}

	var openaiResp openaiGenerateResponse
	if err := json.NewDecoder(resp.Body).Decode(&openaiResp); err != nil {
		return nil, providers.DecodeFailure(ctx, fmt.Errorf("failed to decode openai response: %w", err))
	}

	if len(openaiResp.Choices) == 0 {
		return nil, providers.GenerationError(p.Name(), resp)
	}
	mapped := mapGenerateResponse(openaiResp)
	if len(mapped.ToolCalls) > 0 {
		return mapped, nil
	}
	return providers.TextResult(p.Name(), mapped)
}
