package openai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

// GenerateImage uses the image generation endpoint and accepts embedded raster
// data only. The executor validates image format and dimensions before storage.
func (p *OpenAIProvider) GenerateImage(ctx context.Context, req providers.ImageGenerateRequest) (*providers.ImageGenerateResponse, error) {
	if !p.caps.SupportsImageGeneration || req.Model == "" || strings.TrimSpace(req.Prompt) == "" {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.New("image generation requires a configured model and prompt")}
	}
	size := req.Size
	if size == "" {
		size = "1024x1024"
	}
	mimeType := req.MIMEType
	if mimeType == "" {
		mimeType = "image/png"
	}
	body := map[string]any{"model": req.Model, "prompt": req.Prompt, "size": size, "n": 1}
	switch {
	case strings.HasPrefix(req.Model, "gpt-image-") || req.Model == "chatgpt-image-latest":
		switch mimeType {
		case "image/png":
			body["output_format"] = "png"
		case "image/jpeg":
			body["output_format"] = "jpeg"
		default:
			return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.New("image output must be PNG or JPEG")}
		}
	case mimeType == "image/png":
		body["response_format"] = "b64_json"
	default:
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.New("this image model requires PNG output")}
	}
	resp, err := p.imageClient.Post(ctx, "/images/generations", nil, body)
	if err != nil {
		return nil, providers.RequestFailure(ctx, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, providers.GenerationError(p.Name(), resp)
	}
	limit := int64(base64.StdEncoding.EncodedLen(core.MaxImageFileBytes) + 64*1024)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, providers.DecodeFailure(ctx, err)
	}
	var result struct {
		Data []struct {
			Base64 string `json:"b64_json"`
		} `json:"data"`
		Usage struct {
			Input  int `json:"input_tokens"`
			Output int `json:"output_tokens"`
			Total  int `json:"total_tokens"`
		} `json:"usage"`
	}
	if int64(len(raw)) > limit || json.Unmarshal(raw, &result) != nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("invalid or oversized image response")}
	}
	usage := providers.TokenUsage{PromptTokens: result.Usage.Input, CompletionTokens: result.Usage.Output, TotalTokens: result.Usage.Total}
	if len(result.Data) != 1 {
		return &providers.ImageGenerateResponse{Model: req.Model, MIMEType: mimeType, Usage: usage},
			&providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("invalid or oversized image response")}
	}
	data, err := base64.StdEncoding.Strict().DecodeString(result.Data[0].Base64)
	if err != nil || len(data) == 0 || len(data) > core.MaxImageFileBytes {
		return &providers.ImageGenerateResponse{Model: req.Model, MIMEType: mimeType, Usage: usage},
			&providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("invalid or oversized embedded image")}
	}
	return &providers.ImageGenerateResponse{
		Model: req.Model, MIMEType: mimeType, Data: data, Usage: usage,
	}, nil
}
