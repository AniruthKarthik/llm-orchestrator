package providers

import (
	"encoding/json"
	"testing"
)

func TestOpenAICompatibleMessageContent(t *testing.T) {
	unchanged, err := json.Marshal(ChatContent(Message{Content: "text only"}))
	if err != nil || string(unchanged) != `"text only"` {
		t.Fatalf("text encoding changed: %s %v", unchanged, err)
	}
	media, err := json.Marshal(ChatContent(Message{Content: "caption", Images: []ImageInput{{MIMEType: "image/png", Base64: "example"}}}))
	if err != nil || string(media) != `[{"type":"text","text":"caption"},{"type":"image_url","image_url":{"url":"data:image/png;base64,example"}}]` {
		t.Fatalf("wrong image encoding: %s %v", media, err)
	}
}
