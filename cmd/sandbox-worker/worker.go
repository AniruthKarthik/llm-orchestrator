package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	offlineDestination = "offline.invalid"
	keysOperation      = "json.keys"
	maxInputBytes      = 32 << 10
	maxOutputBytes     = 64 << 10
	maxClaimBytes      = 256 << 10
	maxJobTime         = 10 * time.Second
)

var (
	assignmentIDPattern = regexp.MustCompile(`^asgn-[a-f0-9]{64}$`)
	workerKeyPattern    = regexp.MustCompile(`^wrk-[A-Za-z0-9-]{1,100}$`)
)

type assignment struct {
	ID             string    `json:"id"`
	LeaseEpoch     int       `json:"leaseEpoch"`
	Deadline       time.Time `json:"deadline"`
	ActionType     string    `json:"actionType"`
	Destination    string    `json:"destination"`
	MaxOutputBytes int       `json:"maxOutputBytes"`
	Input          struct {
		Kind         string          `json:"kind"`
		Operation    string          `json:"operation"`
		AllowedHosts []string        `json:"allowedHosts"`
		Data         json.RawMessage `json:"input"`
	} `json:"input"`
}

type keysOutput struct {
	Keys []string `json:"keys"`
}

type receipt struct {
	LeaseEpoch   int             `json:"leaseEpoch"`
	Status       string          `json:"status"`
	Output       json.RawMessage `json:"output,omitempty"`
	Error        string          `json:"error,omitempty"`
	runtimeError error
}

type jobRunner func(context.Context, json.RawMessage, int) ([]byte, error)

type worker struct {
	origin string
	key    string
	client *http.Client
	run    jobRunner
}

func newWorker(origin, key string, transport http.RoundTripper, run jobRunner) (*worker, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("worker requires a single HTTPS origin")
	}
	if !workerKeyPattern.MatchString(key) {
		return nil, errors.New("invalid worker credential")
	}
	return &worker{
		origin: "https://" + u.Host, key: key, run: run,
		client: &http.Client{
			Transport: transport, Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

type workerHTTPError int

func (e workerHTTPError) Error() string {
	return fmt.Sprintf("worker API returned HTTP %d", e)
}

func (w *worker) post(ctx context.Context, path string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("could not build worker API request")
	}
	req.Header.Set("Authorization", "Bearer "+w.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, errors.New("worker API request failed")
	}
	return resp, nil
}

func (w *worker) claim(ctx context.Context) (assignment, error) {
	resp, err := w.post(ctx, "/api/v1/worker/claim", nil)
	if err != nil {
		return assignment{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNoContent {
		return assignment{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return assignment{}, workerHTTPError(resp.StatusCode)
	}

	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxClaimBytes+1))
	if err != nil || len(payload) > maxClaimBytes {
		return assignment{}, errors.New("worker assignment response exceeded its limit or could not be read")
	}
	var claimed assignment
	if err := json.Unmarshal(payload, &claimed); err != nil ||
		!assignmentIDPattern.MatchString(claimed.ID) || claimed.LeaseEpoch <= 0 || claimed.Deadline.IsZero() {
		return assignment{}, errors.New("invalid worker assignment identity")
	}
	return claimed, nil
}

func (w *worker) execute(ctx context.Context, claimed assignment) receipt {
	result := receipt{LeaseEpoch: claimed.LeaseEpoch, Status: "FAILED"}
	destination := strings.TrimSpace(claimed.Destination)
	if claimed.ActionType != "sandbox.run" || !strings.EqualFold(strings.TrimSpace(claimed.Input.Kind), "script") || claimed.Input.Operation != keysOperation ||
		(destination != "" && !strings.EqualFold(destination, offlineDestination)) ||
		len(claimed.Input.AllowedHosts) != 1 || !strings.EqualFold(strings.TrimSpace(claimed.Input.AllowedHosts[0]), offlineDestination) {
		result.Error = "unsupported offline worker operation or destination"
		return result
	}
	data := bytes.TrimSpace(claimed.Input.Data)
	if len(data) == 0 || len(data) > maxInputBytes || data[0] != '{' || !json.Valid(data) || claimed.MaxOutputBytes <= 0 {
		result.Error = "invalid offline worker input or output limit"
		return result
	}
	remaining := time.Until(claimed.Deadline)
	if remaining <= 0 {
		result.Error = "assignment deadline expired"
		return result
	}
	// Leave room for container teardown and settlement when the lease is short.
	jobCtx, cancel := context.WithTimeout(ctx, min(maxJobTime, remaining-min(remaining/4, time.Second)))
	defer cancel()
	limit := min(claimed.MaxOutputBytes, maxOutputBytes)
	raw, err := w.run(jobCtx, data, limit)
	if err != nil || len(raw) > limit {
		result.Error = "offline job failed or exceeded its time or output limit"
		if errors.Is(err, errWorkerRuntime) {
			result.runtimeError = err
		}
		return result
	}
	var output keysOutput
	if err := json.Unmarshal(raw, &output); err != nil || output.Keys == nil {
		result.Error = "invalid offline job output"
		return result
	}
	canonical, err := json.Marshal(output)
	if err != nil || len(canonical) > limit {
		result.Error = "serialized offline job output exceeds the assignment limit"
		return result
	}
	result.Status, result.Output = "SUCCEEDED", canonical
	return result
}

func (w *worker) submit(ctx context.Context, claimed assignment, result receipt) error {
	body, err := json.Marshal(result)
	if err != nil {
		return errors.New("could not encode worker receipt")
	}
	ctx, cancel := context.WithDeadline(ctx, claimed.Deadline)
	defer cancel()
	for attempt := range 3 {
		resp, postErr := w.post(ctx, "/api/v1/worker/assignments/"+claimed.ID+"/result", body)
		if postErr == nil {
			_ = resp.Body.Close()
			switch status := resp.StatusCode; status {
			case http.StatusOK:
				return nil
			default:
				postErr = workerHTTPError(status)
				if status != http.StatusTooManyRequests && status < http.StatusInternalServerError {
					return postErr
				}
			}
		}
		err = postErr
		if attempt < 2 && !waitFor(ctx, time.Duration(attempt+1)*100*time.Millisecond) {
			break
		}
	}
	return err
}

func (w *worker) poll(ctx context.Context) (bool, error) {
	claimed, err := w.claim(ctx)
	if err != nil || claimed.ID == "" {
		return false, err
	}
	result := w.execute(ctx, claimed)
	return true, errors.Join(w.submit(ctx, claimed, result), result.runtimeError)
}

func waitFor(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
