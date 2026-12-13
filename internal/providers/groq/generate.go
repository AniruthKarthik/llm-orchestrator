package groq

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func (p *GroqProvider) Generate(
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
		return nil, providers.RequestFailure(ctx, fmt.Errorf("groq request failed: %w", err))
	}

	// Always close the body
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, providers.GenerationError(p.Name(), resp)
	}

	var groqResp groqGenerateResponse

	if err := json.NewDecoder(resp.Body).Decode(&groqResp); err != nil {
		return nil, providers.DecodeFailure(ctx, fmt.Errorf("failed to decode groq response: %w", err))
	}

	if len(groqResp.Choices) == 0 {
		return nil, providers.GenerationError(p.Name(), resp)
	}
	return providers.TextResult(p.Name(), mapGenerateResponse(groqResp))
}
