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
	case "openai/gpt-4.1-mini", "openai/gpt-4.1":
		return 128_000
	case "openai/gpt-4o", "openai/gpt-4o-mini":
		return 128_000
	default:
		return 8192
	}
}
