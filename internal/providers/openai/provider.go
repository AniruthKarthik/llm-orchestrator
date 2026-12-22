package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/httpclient"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

type OpenAIProvider struct {
	name        string
	caps        providers.Capabilities
	client      *httpclient.Client
	imageClient *httpclient.Client
}

const imageRequestTimeout = 2 * time.Minute

func NewOpenAIProvider(apiKey string) *OpenAIProvider {
	const endpoint = "https://api.openai.com/v1"
	return &OpenAIProvider{
		name: "openai",
		caps: providers.Capabilities{
			SupportsTools:              true,
			SupportsStreaming:          false,
			SupportsVision:             true,
			SupportsImageGeneration:    true,
			SupportsAudioTranscription: true,
			SupportsSpeechSynthesis:    true,
		},
		client:      httpclient.NewClient(apiKey, endpoint, 30*time.Second),
		imageClient: httpclient.NewClient(apiKey, endpoint, imageRequestTimeout),
	}
}

// NewCompatibleProvider builds an adapter for an OpenAI-compatible hosted or local endpoint.
// When localOnly is true, the transport blocks redirects and refuses non-loopback/private hosts.
func NewCompatibleProvider(name, baseURL, apiKey string, caps providers.Capabilities, localOnly bool) *OpenAIProvider {
	if name == "" {
		name = "openai"
	}
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	hc := &http.Client{Timeout: 30 * time.Second}
	if localOnly {
		hc.Transport = localOnlyRoundTripper{base: http.DefaultTransport}
		hc.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
			return fmt.Errorf("local-only provider forbids HTTP redirects")
		}
	}
	imageHTTP := *hc
	imageHTTP.Timeout = imageRequestTimeout
	return &OpenAIProvider{
		name:        name,
		caps:        caps,
		client:      httpclient.NewClientWithHTTP(apiKey, baseURL, hc),
		imageClient: httpclient.NewClientWithHTTP(apiKey, baseURL, &imageHTTP),
	}
}

type localOnlyRoundTripper struct {
	base http.RoundTripper
}

func (t localOnlyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	host := strings.Trim(strings.ToLower(req.URL.Hostname()), "[]")
	isLocal := host == "localhost" || strings.HasSuffix(host, ".local")
	if !isLocal {
		if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
			isLocal = true
		}
	}
	if !isLocal {
		return nil, fmt.Errorf("local-only egress blocked for host %q", req.URL.Hostname())
	}
	return t.base.RoundTrip(req)
}

func (p *OpenAIProvider) Name() string {
	if p.name == "" {
		return "openai"
	}
	return p.name
}

func (p *OpenAIProvider) Capabilities() providers.Capabilities {
	return p.caps
}

func (p *OpenAIProvider) ListModels(ctx context.Context) ([]string, error) {
	resp, err := p.client.Get(ctx, "/models", nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != 200 {
		return nil, providers.GenerationError(p.Name(), resp)
	}

	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}

	models := make([]string, 0, len(result.Data))
	for _, m := range result.Data {
		models = append(models, m.ID)
	}
	return models, nil
}
