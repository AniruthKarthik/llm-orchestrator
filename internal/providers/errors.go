package providers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ResponseError describes a provider response without exposing its raw body.
type ResponseError struct {
	Provider string
	Status   int
	Delay    time.Duration
	usage    TokenUsage
}

func (e *ResponseError) Error() string {
	if e.Status == http.StatusOK {
		return e.Provider + " returned no generation results"
	}
	return fmt.Sprintf("%s returned HTTP %d", e.Provider, e.Status)
}

func (e *ResponseError) ReportedUsage() TokenUsage { return e.usage }

func (e *ResponseError) Retryable() bool {
	return e.Status == http.StatusTooManyRequests || e.Status == http.StatusRequestTimeout ||
		e.Status >= http.StatusInternalServerError
}

// TextResult validates the text response expected by the current task interface.
func TextResult(provider string, result *GenerateResponse) (*GenerateResponse, error) {
	if result == nil {
		return nil, &ResponseError{Provider: provider, Status: http.StatusOK}
	}
	if strings.TrimSpace(result.Content) == "" {
		return nil, &ResponseError{Provider: provider, Status: http.StatusOK, usage: result.Usage}
	}
	return result, nil
}

func GenerationError(name string, response *http.Response) error {
	err := &ResponseError{Provider: name, Status: response.StatusCode}
	hint := response.Header.Get("Retry-After")
	if seconds, parseErr := strconv.Atoi(hint); parseErr == nil {
		err.Delay = time.Duration(max(0, min(60, seconds))) * time.Second
	} else if stamp, dateErr := http.ParseTime(hint); dateErr == nil {
		err.Delay = max(0, min(time.Minute, time.Until(stamp)))
	}
	return err
}

func CanRetry(err error) bool {
	if err == nil {
		return false
	}
	kind := failureKind(err)
	return kind == "" || kind == FailureTransient || kind == FailureThrottled
}

func RetryDelay(err error) time.Duration {
	var response *ResponseError
	if errors.As(err, &response) {
		return response.Delay
	}
	return 0
}

// FailureKind classifies generation failures across providers.
type FailureKind string

const (
	FailureCanceled      FailureKind = "canceled"
	FailureConfiguration FailureKind = "configuration"
	FailureThrottled     FailureKind = "throttled"
	FailureTransient     FailureKind = "transient"
	FailureResponse      FailureKind = "response"
)

type GenerationFailure struct {
	Kind FailureKind
	Err  error
}

func (e *GenerationFailure) Error() string { return e.Err.Error() }
func (e *GenerationFailure) Unwrap() error { return e.Err }

func RequestFailure(ctx context.Context, err error) error {
	kind := FailureConfiguration
	var transport *url.Error
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		kind = FailureCanceled
	} else if errors.As(err, &transport) {
		kind = FailureTransient
	}
	return &GenerationFailure{Kind: kind, Err: err}
}

// DecodeFailure distinguishes a caller cancellation or transport timeout
// from an HTTP response that violates the adapter's response contract.
func DecodeFailure(ctx context.Context, err error) error {
	kind := FailureResponse
	var transport net.Error
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		kind = FailureCanceled
	} else if errors.As(err, &transport) && transport.Timeout() {
		kind = FailureTransient
	}
	return &GenerationFailure{Kind: kind, Err: err}
}

func (e *ResponseError) Kind() FailureKind {
	switch {
	case e.Status == http.StatusTooManyRequests:
		return FailureThrottled
	case e.Status == http.StatusRequestTimeout || e.Status >= http.StatusInternalServerError:
		return FailureTransient
	case e.Status >= http.StatusBadRequest:
		return FailureConfiguration
	default:
		return FailureResponse
	}
}

func failureKind(err error) FailureKind {
	var failure *GenerationFailure
	var response *ResponseError
	switch {
	case errors.As(err, &failure):
		return failure.Kind
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return FailureCanceled
	case errors.As(err, &response):
		return response.Kind()
	default:
		return ""
	}
}

func CanFallback(err error) bool {
	kind := failureKind(err)
	return kind == FailureTransient || kind == FailureThrottled
}

// IsThrottled reports whether err represents a provider rate-limit response.
func IsThrottled(err error) bool {
	return failureKind(err) == FailureThrottled
}
