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

func TestContextWindowsAndTokenCounting(t *testing.T) {
	if DefaultContextWindow("openai", "gpt-4.1") != 128_000 {
		t.Fatal("unexpected openai window")
	}
	if DefaultContextWindow("anthropic", "claude-sonnet-4") != 200_000 {
		t.Fatal("unexpected anthropic window")
	}
	if DefaultContextWindow("unknown", "m") != 8192 {
		t.Fatal("unexpected default window")
	}
	req := GenerateRequest{Messages: []Message{
		{Role: "system", Content: "abc"},
		{Role: "user", Content: "defg", Images: []ImageInput{{MIMEType: "image/png", Base64: "x"}}},
	}}
	if got := CountRequestTokens(req, 32, 2048); got != 32+3+4+2048 {
		t.Fatalf("unexpected token count: %d", got)
	}
}
