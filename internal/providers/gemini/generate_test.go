package gemini

import (
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/httpclient"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/providertest"
)

func TestGenerateHTTPContract(t *testing.T) {
	providertest.Generation(t, func(url string, timeout time.Duration) providers.Provider {
		return &GeminiProvider{client: httpclient.NewClient("fake", url, timeout)}
	}, `{"candidates":[{"content":{"parts":[{"text":"result"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3,"totalTokenCount":5}}`)
}
