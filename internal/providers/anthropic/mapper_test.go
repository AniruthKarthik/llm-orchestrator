package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func TestMapsInlineImage(t *testing.T) {
	req := mapGenerateRequest(providers.GenerateRequest{Messages: []providers.Message{
		{Role: "system", Content: "system"}, {Role: "user", Content: "caption", Images: []providers.ImageInput{{MIMEType: "image/png", Base64: "data"}}},
	}})
	wire, err := json.Marshal(req)
	if err != nil || !strings.Contains(string(wire), `"source":{"type":"base64","media_type":"image/png","data":"data"}`) ||
		!strings.Contains(string(wire), `"system":"system"`) {
		t.Fatalf("unexpected wire request %s: %v", wire, err)
	}
}
