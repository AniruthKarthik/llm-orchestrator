package observer

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type ModelRate struct {
	InputUSDPerMillion  float64    `json:"inputUsdPerMillion"`
	OutputUSDPerMillion float64    `json:"outputUsdPerMillion"`
	Image               *ImageRate `json:"image,omitempty"`
	Audio               *ImageRate `json:"audio,omitempty"`
	ImageOnly           bool       `json:"-"`
}

type ImageRate struct {
	USDMicrosPerRequest *int64 `json:"usdMicrosPerRequest,omitempty"`
	MaxTokens           *int64 `json:"maxTokens,omitempty"`
}

type modelAnalytics struct {
	Provider     string   `json:"provider"`
	Model        string   `json:"model"`
	Calls        int      `json:"calls"`
	InputTokens  int64    `json:"inputTokens"`
	OutputTokens int64    `json:"outputTokens"`
	EstimatedUSD *float64 `json:"estimatedUsd,omitempty"`
	P50MS        *float64 `json:"p50Ms,omitempty"`
	P95MS        *float64 `json:"p95Ms,omitempty"`
	observations []float64
}

type RunAnalytics struct {
	DurationMS    *int64           `json:"durationMs,omitempty"`
	Attempts      int              `json:"attempts"`
	PricedCalls   int              `json:"pricedCalls"`
	UnpricedCalls int              `json:"unpricedCalls"`
	EstimatedUSD  *float64         `json:"estimatedUsd,omitempty"`
	Models        []modelAnalytics `json:"models"`
}

func ParseModelPricing(raw string) (map[string]ModelRate, error) {
	if raw == "" {
		return nil, nil
	}
	var config map[string]struct {
		Input  *float64   `json:"inputUsdPerMillion"`
		Output *float64   `json:"outputUsdPerMillion"`
		Image  *ImageRate `json:"image"`
		Audio  *ImageRate `json:"audio"`
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("expected one JSON object")
	}
	rates := make(map[string]ModelRate, len(config))
	for id, price := range config {
		provider, model, found := strings.Cut(id, "/")
		if !found || provider == "" || model == "" {
			return nil, fmt.Errorf("invalid price key %q", id)
		}
		if image := price.Image; image != nil {
			if (image.USDMicrosPerRequest == nil && image.MaxTokens == nil) ||
				(image.USDMicrosPerRequest != nil && (*image.USDMicrosPerRequest < 0 || *image.USDMicrosPerRequest > 1_000_000_000)) ||
				(image.MaxTokens != nil && (*image.MaxTokens < 0 || *image.MaxTokens > 1_000_000_000)) {
				return nil, fmt.Errorf("invalid image pricing or token bound for %q", id)
			}
		}
		if audio := price.Audio; audio != nil {
			if (audio.USDMicrosPerRequest == nil && audio.MaxTokens == nil) ||
				(audio.USDMicrosPerRequest != nil && (*audio.USDMicrosPerRequest < 0 || *audio.USDMicrosPerRequest > 1_000_000_000)) ||
				(audio.MaxTokens != nil && (*audio.MaxTokens < 0 || *audio.MaxTokens > 1_000_000_000)) {
				return nil, fmt.Errorf("invalid audio pricing or token bound for %q", id)
			}
		}
		if (price.Image != nil || price.Audio != nil) && price.Input == nil && price.Output == nil {
			rates[id] = ModelRate{Image: price.Image, Audio: price.Audio, ImageOnly: true}
			continue
		}
		if price.Input == nil || price.Output == nil ||
			*price.Input < 0 || *price.Output < 0 || *price.Input > 1_000_000 || *price.Output > 1_000_000 {
			return nil, fmt.Errorf("invalid or incomplete price for %q", id)
		}
		rates[id] = ModelRate{InputUSDPerMillion: *price.Input, OutputUSDPerMillion: *price.Output, Image: price.Image, Audio: price.Audio}
	}
	return rates, nil
}

func ModelUsage(run store.RunDetail, entries []store.EventRecord, rates map[string]ModelRate) RunAnalytics {
	result := RunAnalytics{Attempts: len(run.Attempts), Models: []modelAnalytics{}}
	if run.StartedAt != nil && run.FinishedAt != nil && !run.FinishedAt.Before(*run.StartedAt) {
		duration := run.FinishedAt.Sub(*run.StartedAt).Milliseconds()
		result.DurationMS = &duration
	}
	type identity struct{ provider, model string }
	groups := make(map[identity]*modelAnalytics)
	for _, entry := range entries {
		key := identity{}
		key.provider, _ = entry.Payload["provider"].(string)
		key.model, _ = entry.Payload["model"].(string)
		if key.model == "" {
			key.model = "unknown"
		}
		group := groups[key]
		if group == nil {
			group = &modelAnalytics{Provider: key.provider, Model: key.model}
			groups[key] = group
		}
		group.Calls++
		input, inputKnown := metricNumber(entry.Payload, "prompt_tokens")
		output, outputKnown := metricNumber(entry.Payload, "completion_tokens")
		group.InputTokens += int64(input)
		group.OutputTokens += int64(output)
		if value, known := metricNumber(entry.Payload, "latency_ms"); known {
			group.observations = append(group.observations, value)
		}
		var cost float64
		var priced bool
		if entry.Payload["operation"] == "image.generate" || entry.Payload["operation"] == "audio.transcribe" || entry.Payload["operation"] == "audio.synthesize" {
			cost, priced = metricNumber(entry.Payload, "estimated_usd_micros")
			cost /= 1_000_000
		} else if rate, known := rates[key.provider+"/"+key.model]; known && !rate.ImageOnly && inputKnown && outputKnown {
			cost, priced = (input*rate.InputUSDPerMillion+output*rate.OutputUSDPerMillion)/1_000_000, true
		}
		if priced {
			if group.EstimatedUSD == nil {
				group.EstimatedUSD = new(float64)
			}
			*group.EstimatedUSD += cost
			if result.EstimatedUSD == nil {
				result.EstimatedUSD = new(float64)
			}
			*result.EstimatedUSD += cost
			result.PricedCalls++
		} else {
			result.UnpricedCalls++
		}
	}
	for _, group := range groups {
		if len(group.observations) > 0 {
			sort.Float64s(group.observations)
			group.P50MS = percentile(group.observations, .50)
			group.P95MS = percentile(group.observations, .95)
		}
		result.Models = append(result.Models, *group)
	}
	sort.Slice(result.Models, func(i, j int) bool {
		a, b := result.Models[i], result.Models[j]
		if a.Provider == b.Provider {
			return a.Model < b.Model
		}
		return a.Provider < b.Provider
	})
	return result
}

func metricNumber(payload map[string]any, key string) (float64, bool) {
	var n float64
	switch value := payload[key].(type) {
	case int:
		n = float64(value)
	case int64:
		n = float64(value)
	case float64:
		n = value
	default:
		return 0, false
	}
	if n < 0 || n > 1_000_000_000 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

func percentile(sorted []float64, p float64) *float64 {
	value := sorted[int(math.Ceil(float64(len(sorted))*p))-1]
	return &value
}
