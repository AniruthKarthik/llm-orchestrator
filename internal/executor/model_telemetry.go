package executor

import (
	"context"
	"errors"
	"time"
)

const (
	modelTelemetrySamples     = 64
	modelTelemetryConnections = 256
)

// ModelConnectionTelemetry summarizes recent provider generation calls in this runtime.
type ModelConnectionTelemetry struct {
	SampleCount      int       `json:"sampleCount"`
	SuccessCount     int       `json:"successCount"`
	ErrorCount       int       `json:"errorCount"`
	AverageLatencyMs float64   `json:"averageLatencyMs"`
	LastLatencyMs    float64   `json:"lastLatencyMs"`
	LastObservedAt   time.Time `json:"lastObservedAt"`
}

type modelAttemptSample struct {
	latency time.Duration
	success bool
}

type modelAttemptHistory struct {
	samples        [modelTelemetrySamples]modelAttemptSample
	next           int
	count          int
	lastObservedAt time.Time
	lastSequence   uint64
}

func (p *ModelPool) recordModelSample(id string, latency time.Duration, err error) {
	if id == "" || errors.Is(err, context.Canceled) {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	history := p.telemetry[id]
	if history == nil {
		if len(p.telemetry) >= modelTelemetryConnections {
			var oldestID string
			var oldestSequence uint64
			for candidate, entry := range p.telemetry {
				if oldestID == "" || entry.lastSequence < oldestSequence {
					oldestID, oldestSequence = candidate, entry.lastSequence
				}
			}
			delete(p.telemetry, oldestID)
		}
		history = &modelAttemptHistory{}
		p.telemetry[id] = history
	}

	history.samples[history.next] = modelAttemptSample{latency: latency, success: err == nil}
	history.next = (history.next + 1) % len(history.samples)
	history.count = min(history.count+1, len(history.samples))
	history.lastObservedAt = p.now().UTC()
	p.telemetrySequence++
	history.lastSequence = p.telemetrySequence
}

// ConnectionTelemetry returns the current rolling observed generation metrics.
func (p *ModelPool) ConnectionTelemetry(id string) (ModelConnectionTelemetry, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	history := p.telemetry[id]
	if history == nil {
		return ModelConnectionTelemetry{}, false
	}

	last := history.samples[(history.next+len(history.samples)-1)%len(history.samples)]
	result := ModelConnectionTelemetry{
		SampleCount: history.count, LastObservedAt: history.lastObservedAt,
		LastLatencyMs: float64(last.latency) / float64(time.Millisecond),
	}
	var sumMillis float64
	for _, sample := range history.samples[:history.count] {
		sumMillis += float64(sample.latency) / float64(time.Millisecond)
		if sample.success {
			result.SuccessCount++
		}
	}
	result.ErrorCount = result.SampleCount - result.SuccessCount
	result.AverageLatencyMs = sumMillis / float64(result.SampleCount)
	return result, true
}
