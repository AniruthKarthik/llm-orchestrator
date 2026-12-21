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

const MaxAudioBytes = 8 << 20

type Capabilities struct {
	SupportsTools              bool
	SupportsStreaming          bool
	SupportsVision             bool
	SupportsImageGeneration    bool
	SupportsAudioTranscription bool
	SupportsSpeechSynthesis    bool
}

type TranscriptSegment struct {
	StartSec float64 `json:"startSec"`
	EndSec   float64 `json:"endSec"`
	Text     string  `json:"text"`
	Speaker  string  `json:"speaker,omitempty"`
}

type AudioTranscribeRequest struct {
	Model    string
	FileName string
	MIMEType string
	Data     []byte
	Language string
	Prompt   string
	Metadata map[string]any
}

type AudioTranscribeResponse struct {
	Model       string
	Text        string
	Language    string
	DurationSec float64
	Segments    []TranscriptSegment
	Usage       TokenUsage
}

// AudioTranscriber is an optional interface implemented by providers that support
// speech-to-text transcription with timing metadata.
type AudioTranscriber interface {
	TranscribeAudio(ctx context.Context, req AudioTranscribeRequest) (*AudioTranscribeResponse, error)
}

type SpeechSynthesizeRequest struct {
	Model    string
	Input    string
	Voice    string
	Format   string
	Speed    float64
	Metadata map[string]any
}

type SpeechSynthesizeResponse struct {
	Model       string
	MIMEType    string
	Data        []byte
	DurationSec float64
	Usage       TokenUsage
}

// SpeechSynthesizer is an optional interface implemented by providers that support
// text-to-speech synthesis returning real audio bytes.
type SpeechSynthesizer interface {
	SynthesizeSpeech(ctx context.Context, req SpeechSynthesizeRequest) (*SpeechSynthesizeResponse, error)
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
