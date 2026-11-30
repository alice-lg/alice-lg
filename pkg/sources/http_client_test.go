package sources

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const responseTimeoutTest = 200 * time.Millisecond

func TestNewHTTPClientLetsBodyOutlastResponseTimeout(t *testing.T) {
	const body = `{"status": "ok"}`
	server := httptest.NewServer(http.HandlerFunc(
		func(res http.ResponseWriter, req *http.Request) {
			// The headers go out at once and the body follows after
			// twice the response timeout.
			res.Header().Set("Content-Type", "application/json")
			res.WriteHeader(http.StatusOK)
			res.(http.Flusher).Flush()
			select {
			case <-time.After(2 * responseTimeoutTest):
			case <-req.Context().Done():
				return
			}
			fmt.Fprint(res, body)
		}))
	t.Cleanup(server.Close)

	req, err := http.NewRequestWithContext(
		context.Background(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := NewHTTPClient(responseTimeoutTest).Do(req)
	if err != nil {
		t.Fatalf("headers sent at once, request failed: %v", err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("body sent after %s cut off with a response timeout of %s: %v",
			2*responseTimeoutTest, responseTimeoutTest, err)
	}
	if string(got) != body {
		t.Errorf("expected body %s, got %s", body, got)
	}
}
