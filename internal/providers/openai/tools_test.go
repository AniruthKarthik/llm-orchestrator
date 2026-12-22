package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/httpclient"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func TestOpenAIToolCallRoundTrip(t *testing.T) {
	var seenReq map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			_ = r.Body.Close()
		}()
		if err := json.NewDecoder(r.Body).Decode(&seenReq); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-1",
			"model":"gpt-4o-mini",
			"choices":[{
				"message":{
					"content":null,
					"tool_calls":[{"id":"call_1","type":"function","function":{"name":"crm.get","arguments":"{\"id\":\"42\"}"}}]
				},
				"finish_reason":"tool_calls"
			}],
			"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}
		}`))
	}))
	defer server.Close()

	p := &OpenAIProvider{client: httpclient.NewClient("fake-key", server.URL, 5*time.Second)}
	resp, err := p.Generate(context.Background(), providers.GenerateRequest{
		Model: "gpt-4o-mini",
		Messages: []providers.Message{
			{Role: "user", Content: "Fetch contact 42"},
			{Role: "tool", ToolCallID: "call_0", Content: `{"ok":true}`},
		},
		Tools: []providers.ToolDefinition{
			{Name: "crm.get", Description: "Get contact", InputSchema: map[string]any{"type": "object"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_1" || resp.ToolCalls[0].Name != "crm.get" || resp.ToolCalls[0].Arguments["id"] != "42" {
		t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
	}
	if tools, ok := seenReq["tools"].([]any); !ok || len(tools) != 1 {
		t.Fatalf("request missing mapped tools: %+v", seenReq)
	}
	msgs := seenReq["messages"].([]any)
	if msgs[1].(map[string]any)["tool_call_id"] != "call_0" {
		t.Fatalf("tool_call_id not forwarded: %+v", msgs[1])
	}
}
