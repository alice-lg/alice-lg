package birdwatcher

// Http Birdwatcher Client

import (
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Birdwatcher answers 429 Too Many Requests past its rate limit.
// Such an answer is retried, at most retryAttemptsMax requests in
// all. The wait before a retry starts at retryWaitFirst and doubles
// each time, plus up to half of it as jitter, unless the answer
// carries a Retry-After of whole seconds up to retryAfterMax.
const (
	retryAttemptsMax = 5
	retryWaitFirst   = time.Second
	retryAfterMax    = time.Minute
)

// retrySleep waits between attempts; tests replace it.
var retrySleep = sleepContext

// ClientResponse is a json key value mapping
type ClientResponse map[string]any

// A Client uses the http client to talk
// to the birdwatcher API.
type Client struct {
	api string
}

// NewClient creates a new client instance
func NewClient(api string) *Client {
	// Strip trailing slashes from api base
	api = strings.TrimSuffix(api, "/")

	client := &Client{
		api: api,
	}
	return client
}

// GetEndpoint makes an API request and returns the
// response. The response body will be parsed further
// downstream. An answer of 429 Too Many Requests is
// retried while the context allows.
func (c *Client) GetEndpoint(
	ctx context.Context,
	endpoint string,
) (*http.Response, error) {
	client := &http.Client{}
	url := c.api + endpoint
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	for attempt := 1; ; attempt++ {
		res, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if res.StatusCode != http.StatusTooManyRequests ||
			attempt == retryAttemptsMax {
			return res, nil
		}
		wait := retryWait(attempt, res.Header)
		res.Body.Close()
		if err := retrySleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// retryWait is the wait after the given attempt was answered
// with 429 Too Many Requests.
func retryWait(attempt int, header http.Header) time.Duration {
	seconds, err := strconv.Atoi(header.Get("Retry-After"))
	if err == nil && seconds >= 0 &&
		seconds <= int(retryAfterMax/time.Second) {
		return time.Duration(seconds) * time.Second
	}
	backoff := retryWaitFirst << (attempt - 1)
	return backoff + rand.N(backoff/2)
}

// sleepContext waits for d, or until ctx ends.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// GetJSON makes an API request.
// Parse JSON response and return map or error.
func (c *Client) GetJSON(
	ctx context.Context,
	endpoint string,
) (ClientResponse, error) {
	res, err := c.GetEndpoint(ctx, endpoint)
	if err != nil {
		return ClientResponse{}, err
	}

	// Read body
	defer res.Body.Close()
	payload, err := io.ReadAll(res.Body)
	if err != nil {
		return ClientResponse{}, err
	}

	// Decode json payload
	result := make(ClientResponse)
	err = json.Unmarshal(payload, &result)
	if err != nil {
		return ClientResponse{}, err
	}
	return result, nil
}
