package birdwatcher

// Http Birdwatcher Client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// ClientResponse is a json key value mapping
type ClientResponse map[string]any

// ResponseError is an answer from birdwatcher with a status
// outside 2xx, such as a 500 when bird is unreachable or a
// 429 when the rate limit is reached.
type ResponseError struct {
	Endpoint   string
	StatusCode int
	Status     string
	// BirdError is the error text of a JSON error body.
	BirdError string
}

func (e *ResponseError) Error() string {
	if e.BirdError != "" {
		return fmt.Sprintf(
			"birdwatcher answered %s for %s: %s",
			e.Status, e.Endpoint, e.BirdError)
	}
	return fmt.Sprintf(
		"birdwatcher answered %s for %s", e.Status, e.Endpoint)
}

// errorBodyMaxBytes caps how much of an error answer is read
// for the error text birdwatcher sends with it.
const errorBodyMaxBytes = 4096

// newResponseError reads the error text from the body of an
// answer outside 2xx and closes the body.
func newResponseError(endpoint string, res *http.Response) *ResponseError {
	defer res.Body.Close()
	resErr := &ResponseError{
		Endpoint:   endpoint,
		StatusCode: res.StatusCode,
		Status:     res.Status,
	}
	payload, err := io.ReadAll(io.LimitReader(res.Body, errorBodyMaxBytes))
	if err != nil {
		return resErr
	}
	body := struct {
		Error string `json:"error"`
	}{}
	if err := json.Unmarshal(payload, &body); err == nil {
		resErr.BirdError = body.Error
	}
	return resErr
}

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
// downstream. An answer outside 2xx is returned as a
// ResponseError.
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

	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < http.StatusOK ||
		res.StatusCode >= http.StatusMultipleChoices {
		return nil, newResponseError(endpoint, res)
	}
	return res, nil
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
