package providers

type ImageInput struct {
	MIMEType string
	Base64   string
}

type chatImageURL struct {
	URL string `json:"url"`
}

type chatContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *chatImageURL `json:"image_url,omitempty"`
}

// ChatContent encodes the content shared by OpenAI-compatible chat endpoints.
func ChatContent(message Message) any {
	if len(message.Images) == 0 {
		return message.Content
	}
	parts := make([]chatContentPart, 0, len(message.Images)+1)
	if message.Content != "" {
		parts = append(parts, chatContentPart{Type: "text", Text: message.Content})
	}
	for _, image := range message.Images {
		parts = append(parts, chatContentPart{Type: "image_url", ImageURL: &chatImageURL{
			URL: "data:" + image.MIMEType + ";base64," + image.Base64,
		}})
	}
	return parts
}

// DefaultContextWindow provides conservative local budgets for known model families.
// The task can declare the context window for a specific deployment.
func DefaultContextWindow(provider, model string) int {
	switch provider + "/" + model {
	case "openai/gpt-4.1-mini", "openai/gpt-4.1", "openai/gpt-4o", "openai/gpt-4o-mini":
		return 128_000
	case "anthropic/claude-3-5-sonnet", "anthropic/claude-3-7-sonnet", "anthropic/claude-sonnet-4":
		return 200_000
	case "gemini/gemini-2.5-pro", "gemini/gemini-2.5-flash", "gemini/gemini-2.0-flash":
		return 128_000
	case "groq/llama-3.3-70b-versatile":
		return 32_768
	default:
		return 8192
	}
}

// EstimateTokens returns a conservative text token estimate (one token per UTF-8 byte).
func EstimateTokens(text string) int {
	return len(text)
}

// CountRequestTokens estimates total input tokens across all messages, including
// per-message overhead and reserved image tokens.
func CountRequestTokens(req GenerateRequest, messageOverhead, imageReserve int) int {
	total := messageOverhead
	for _, msg := range req.Messages {
		total += EstimateTokens(msg.Content) + len(msg.Images)*imageReserve
	}
	return total
}
