package anthropic

import (
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func mapGenerateRequest(req providers.GenerateRequest) anthropicGenerateRequest {
	msgs := []anthropicMessage{}
	system := ""

	for _, m := range req.Messages {
		if m.Role == "system" {
			if system != "" {
				system += "\n\n"
			}
			system += m.Content
		} else {
			msgs = append(msgs, anthropicMessage{
				Role:    m.Role,
				Content: mapContent(m),
			})
		}
	}

	maxTokens := req.MaxTokens
	if maxTokens == 0 {
		maxTokens = 1024 // Anthropic requires max_tokens
	}

	return anthropicGenerateRequest{
		Model:       req.Model,
		Messages:    msgs,
		System:      system,
		MaxTokens:   maxTokens,
		Temperature: req.Temperature,
	}
}

func mapGenerateResponse(resp anthropicGenerateResponse) *providers.GenerateResponse {
	content := ""
	if len(resp.Content) > 0 {
		content = resp.Content[0].Text
	}

	return &providers.GenerateResponse{
		ID:           resp.ID,
		Model:        resp.Model,
		Content:      content,
		FinishReason: resp.StopReason,
		Usage: providers.TokenUsage{
			PromptTokens:     resp.Usage.InputTokens,
			CompletionTokens: resp.Usage.OutputTokens,
			TotalTokens:      resp.Usage.InputTokens + resp.Usage.OutputTokens,
		},
	}
}

func mapContent(m providers.Message) any {
	if len(m.Images) == 0 {
		return m.Content
	}
	blocks := make([]anthropicContentBlock, 0, len(m.Images)+1)
	if m.Content != "" {
		blocks = append(blocks, anthropicContentBlock{Type: "text", Text: m.Content})
	}
	for _, image := range m.Images {
		blocks = append(blocks, anthropicContentBlock{Type: "image", Source: &anthropicImageSource{
			Type: "base64", MediaType: image.MIMEType, Data: image.Base64,
		}})
	}
	return blocks
}
