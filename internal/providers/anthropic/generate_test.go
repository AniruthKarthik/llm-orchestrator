package anthropic

import (
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/httpclient"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/providertest"
)

func TestGenerateHTTPContract(t *testing.T) {
	providertest.Generation(t, func(url string, timeout time.Duration) providers.Provider {
		return &AnthropicProvider{client: httpclient.NewClient("fake", url, timeout)}
	}, `{"content":[{"type":"text","text":"result"}],"usage":{"input_tokens":2,"output_tokens":3}}`)
}
