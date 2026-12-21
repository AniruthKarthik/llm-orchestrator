package providers

import "context"

type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
}

type ToolCall struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

type Message struct {
	Role       string
	Content    string
	Images     []ImageInput
	ToolCallID string
	ToolCalls  []ToolCall
}

type GenerateRequest struct {
	Model    string
	Messages []Message
	Tools    []ToolDefinition

	Temperature float64
	MaxTokens   int

	Metadata map[string]any
}

type TokenUsage struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
}

type Capabilities struct {
	SupportsTools           bool
	SupportsStreaming       bool
	SupportsVision          bool
	SupportsImageGeneration bool
}

type ImageGenerateRequest struct {
	Model    string
	Prompt   string
	Size     string
	MIMEType string
	Metadata map[string]any
}

type ImageGenerateResponse struct {
	Model    string
	MIMEType string
	Data     []byte
	Width    int
	Height   int
	Usage    TokenUsage
}

// ImageGenerator is an optional interface implemented by providers that support
// real image generation. Callers must fail visibly rather than substituting a placeholder.
type ImageGenerator interface {
	GenerateImage(ctx context.Context, req ImageGenerateRequest) (*ImageGenerateResponse, error)
}

type GenerateResponse struct {
	ID           string
	Model        string
	Content      string
	FinishReason string
	ToolCalls    []ToolCall
	Usage        TokenUsage
	Raw          map[string]any
}

type StreamChunk struct {
	Content string
	Done    bool
}
