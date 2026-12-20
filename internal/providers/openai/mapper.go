package openai

import (
	"encoding/json"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func mapGenerateRequest(req providers.GenerateRequest) openaiGenerateRequest {
	msgs := make([]openaiMessage, len(req.Messages))
	for i, m := range req.Messages {
		msg := openaiMessage{
			Role:       m.Role,
			Content:    providers.ChatContent(m),
			ToolCallID: m.ToolCallID,
		}
		if len(m.ToolCalls) > 0 {
			calls := make([]openaiToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				rawArgs, _ := json.Marshal(tc.Arguments)
				if len(rawArgs) == 0 || string(rawArgs) == "null" {
					rawArgs = []byte("{}")
				}
				calls[j].ID = tc.ID
				calls[j].Type = "function"
				calls[j].Function.Name = tc.Name
				calls[j].Function.Arguments = string(rawArgs)
			}
			msg.ToolCalls = calls
			if m.Content == "" && len(m.Images) == 0 {
				msg.Content = nil
			}
		}
		msgs[i] = msg
	}
	var tools []openaiTool
	if len(req.Tools) > 0 {
		tools = make([]openaiTool, len(req.Tools))
		for i, t := range req.Tools {
			params := t.InputSchema
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools[i] = openaiTool{
				Type: "function",
				Function: openaiFunction{
					Name:        t.Name,
					Description: t.Description,
					Parameters:  params,
				},
			}
		}
	}
	return openaiGenerateRequest{
		Model:       req.Model,
		Messages:    msgs,
		Tools:       tools,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
	}
}

func mapGenerateResponse(resp openaiGenerateResponse) *providers.GenerateResponse {
	content := ""
	finishReason := ""
	var toolCalls []providers.ToolCall
	if len(resp.Choices) > 0 {
		content = resp.Choices[0].Message.Content
		finishReason = resp.Choices[0].FinishReason
		if rawCalls := resp.Choices[0].Message.ToolCalls; len(rawCalls) > 0 {
			toolCalls = make([]providers.ToolCall, 0, len(rawCalls))
			for _, tc := range rawCalls {
				var args map[string]any
				if tc.Function.Arguments != "" {
					if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
						args = map[string]any{"_raw_invalid_json": tc.Function.Arguments}
					}
				}
				toolCalls = append(toolCalls, providers.ToolCall{
					ID:        tc.ID,
					Name:      tc.Function.Name,
					Arguments: args,
				})
			}
		}
	}

	return &providers.GenerateResponse{
		ID:           resp.ID,
		Model:        resp.Model,
		Content:      content,
		FinishReason: finishReason,
		ToolCalls:    toolCalls,
		Usage: providers.TokenUsage{
			PromptTokens:     resp.Usage.PromptTokens,
			CompletionTokens: resp.Usage.CompletionTokens,
			TotalTokens:      resp.Usage.TotalTokens,
		},
	}
}
