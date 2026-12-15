package providers

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestGenerationErrorRetryContract(t *testing.T) {
	for _, test := range []struct {
		status int
		hint   string
		retry  bool
		delay  time.Duration
	}{
		{http.StatusOK, "", false, 0},
		{http.StatusUnauthorized, "", false, 0},
		{http.StatusTooManyRequests, "8", true, 8 * time.Second},
		{http.StatusServiceUnavailable, "900", true, time.Minute},
		{http.StatusBadGateway, "invalid", true, 0},
		{http.StatusRequestTimeout, "", true, 0},
	} {
		t.Run(fmt.Sprint(test.status), func(t *testing.T) {
			response := &http.Response{StatusCode: test.status, Header: http.Header{}}
			response.Header.Set("Retry-After", test.hint)
			err := fmt.Errorf("adapter: %w", GenerationError("fake", response))
			if retry, delay := CanRetry(err), RetryDelay(err); retry != test.retry || delay != test.delay {
				t.Fatalf("retry = %t, delay = %s, want %t, %s", retry, delay, test.retry, test.delay)
			}
		})
	}
}
