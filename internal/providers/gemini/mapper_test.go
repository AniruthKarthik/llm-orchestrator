package gemini

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func TestMapsInlineImage(t *testing.T) {
	req := mapGenerateRequest(providers.GenerateRequest{Messages: []providers.Message{
		{Role: "user", Content: "caption", Images: []providers.ImageInput{{MIMEType: "image/jpeg", Base64: "data"}}},
	}})
	wire, err := json.Marshal(req)
	if err != nil || !strings.Contains(string(wire), `"parts":[{"text":"caption"},{"inlineData":{"mimeType":"image/jpeg","data":"data"}}]`) {
		t.Fatalf("unexpected wire request %s: %v", wire, err)
	}
}
