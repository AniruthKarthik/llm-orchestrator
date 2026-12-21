package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"
)

type Client struct {
	httpClient *http.Client
	apiKey     string
	baseURL    string
}

func NewClient(apikey string, baseURL string, timeout time.Duration) *Client {
	return NewClientWithHTTP(apikey, baseURL, &http.Client{Timeout: timeout})
}

func NewClientWithHTTP(apikey string, baseURL string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		httpClient: httpClient,
		apiKey:     apikey,
		baseURL:    baseURL,
	}
}

func (c *Client) Post(
	ctx context.Context,
	endpoint string,
	headers map[string]string,
	body any,
) (*http.Response, error) {

	jsonBody, err := json.Marshal(body)

	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost,
		c.baseURL+endpoint,
		bytes.NewBuffer(jsonBody),
	)

	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")

	if c.apiKey != "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	for key, val := range headers {
		req.Header.Set(key, val)
	}


	resp, err := c.httpClient.Do(req)

	if err != nil {
		return nil, err
	}

	return resp, nil
}

func (c *Client) PostRaw(
	ctx context.Context,
	endpoint string,
	headers map[string]string,
	contentType string,
	body []byte,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost,
		c.baseURL+endpoint,
		bytes.NewReader(body),
	)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.apiKey != "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	for key, val := range headers {
		req.Header.Set(key, val)
	}
	return c.httpClient.Do(req)
}

func (c *Client) Get(
	ctx context.Context,
	endpoint string,
	headers map[string]string,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet,
		c.baseURL+endpoint,
		nil,
	)
	if err != nil {
		return nil, err
	}

	if c.apiKey != "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	for key, val := range headers {
		req.Header.Set(key, val)
	}

	return c.httpClient.Do(req)
}
