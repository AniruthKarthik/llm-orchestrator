package openai

import (
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/httpclient"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/providertest"
)

func TestGenerateHTTPContract(t *testing.T) {
	providertest.Generation(t, func(url string, timeout time.Duration) providers.Provider {
		return &OpenAIProvider{client: httpclient.NewClient("fake", url, timeout)}
	}, `{"choices":[{"message":{"content":"result"}}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`)
}
