package birdwatcher

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const (
	responseTimeoutTest = 200 * time.Millisecond
	// Generous next to responseTimeoutTest, so a slow runner does not fail.
	responseTimeoutBound = 5 * time.Second
	// How long a call without a response timeout must stay blocked.
	silentServerWait = 500 * time.Millisecond
)

// A route server that accepts every request and never answers, until
// the client gives up or the test ends.
func silentServer(t *testing.T) string {
	t.Helper()
	stop := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(
		func(res http.ResponseWriter, req *http.Request) {
			select {
			case <-req.Context().Done():
			case <-stop:
			}
		}))
	// Cleanups run last in, first out: the handlers return before Close.
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(stop) })
	return server.URL
}

func statusInBackground(ctx context.Context, src Birdwatcher) chan error {
	errc := make(chan error, 1)
	go func() {
		_, err := src.Status(ctx)
		errc <- err
	}()
	return errc
}

func TestStatusGivesUpOnSilentServerWithResponseTimeout(t *testing.T) {
	src := NewBirdwatcher(Config{
		API:             silentServer(t),
		ResponseTimeout: responseTimeoutTest,
		Type:            "multi_table",
	})
	errc := statusInBackground(context.Background(), src)
	select {
	case err := <-errc:
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Errorf("expected a timeout error, got %v", err)
		}
	case <-time.After(responseTimeoutBound):
		t.Fatalf("status request still waiting after %s with a response timeout of %s",
			responseTimeoutBound, responseTimeoutTest)
	}
}

func TestStatusWaitsOnSilentServerWithoutResponseTimeout(t *testing.T) {
	src := NewBirdwatcher(Config{API: silentServer(t), Type: "multi_table"})
	ctx, cancel := context.WithCancel(context.Background())
	errc := statusInBackground(ctx, src)
	select {
	case err := <-errc:
		t.Fatalf("status request ended without a response timeout: %v", err)
	case <-time.After(silentServerWait):
	}
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("expected the cancelled context to end the request, got %v", err)
		}
	case <-time.After(responseTimeoutBound):
		t.Fatal("status request still waiting after its context was cancelled")
	}
}

func TestGetJSONFromAnsweringServerWithResponseTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(res http.ResponseWriter, req *http.Request) {
			res.Header().Set("Content-Type", "application/json")
			fmt.Fprint(res, `{"status": "ok"}`)
		}))
	t.Cleanup(server.Close)

	client := NewClient(server.URL, responseTimeoutTest)
	payload, err := client.GetJSON(context.Background(), "/status")
	if err != nil {
		t.Fatal(err)
	}
	if payload["status"] != "ok" {
		t.Errorf("expected status ok in the answer, got %v", payload)
	}
}
