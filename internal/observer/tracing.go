package observer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// Span represents a single unit of work in a trace.
type Span struct {
	TraceID    string            `json:"traceId"`
	SpanID     string            `json:"spanId"`
	ParentID   string            `json:"parentId,omitempty"`
	Name       string            `json:"name"`
	StartTime  time.Time         `json:"startTime"`
	EndTime    time.Time         `json:"endTime,omitempty"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

// TracingProvider defines the interface for creating and managing spans.
type TracingProvider interface {
	StartSpan(ctx context.Context, name string) (context.Context, *Span)
	EndSpan(span *Span)
}

type spanContextKey struct{}

// DefaultTracingProvider is a simple TracingProvider implementation.
type DefaultTracingProvider struct{}

func (p *DefaultTracingProvider) StartSpan(ctx context.Context, name string) (context.Context, *Span) {
	span := &Span{
		Name:      name,
		StartTime: time.Now().UTC(),
	}
	return ctx, span
}

func (p *DefaultTracingProvider) EndSpan(span *Span) {
	span.EndTime = time.Now().UTC()
}

func randomHexID(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// SpanRecorder keeps a bounded ring of correlated execution spans for inspection.
type SpanRecorder struct {
	mu    sync.RWMutex
	limit int
	spans []Span
}

func NewSpanRecorder(limit int) *SpanRecorder {
	if limit <= 0 {
		limit = 500
	}
	return &SpanRecorder{limit: limit}
}

func (r *SpanRecorder) StartSpan(ctx context.Context, name string) (context.Context, *Span) {
	parent, _ := ctx.Value(spanContextKey{}).(*Span)
	traceID := randomHexID(16)
	parentID := ""
	if parent != nil && parent.TraceID != "" {
		traceID = parent.TraceID
		parentID = parent.SpanID
	}
	span := &Span{
		TraceID:    traceID,
		SpanID:     randomHexID(8),
		ParentID:   parentID,
		Name:       name,
		StartTime:  time.Now().UTC(),
		Attributes: make(map[string]string),
	}
	return context.WithValue(ctx, spanContextKey{}, span), span
}

func (r *SpanRecorder) EndSpan(span *Span) {
	if span == nil {
		return
	}
	span.EndTime = time.Now().UTC()
	attrs := make(map[string]string, len(span.Attributes))
	for k, v := range span.Attributes {
		if isSensitiveAuditKey(k) {
			attrs[k] = "[REDACTED]"
		} else {
			attrs[k] = RedactString(v)
		}
	}
	cp := *span
	cp.Attributes = attrs
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spans = append(r.spans, cp)
	if len(r.spans) > r.limit {
		r.spans = append([]Span(nil), r.spans[len(r.spans)-r.limit:]...)
	}
}

func (r *SpanRecorder) ListByRun(runID string) []Span {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := []Span{}
	for _, span := range r.spans {
		if runID == "" || span.Attributes["run_id"] == runID {
			cp := span
			attrs := make(map[string]string, len(span.Attributes))
			for k, v := range span.Attributes {
				attrs[k] = v
			}
			cp.Attributes = attrs
			result = append(result, cp)
		}
	}
	return result
}
