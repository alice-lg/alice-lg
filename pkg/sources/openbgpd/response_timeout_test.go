package openbgpd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alice-lg/alice-lg/pkg/sources"
)

const (
	responseTimeoutTest = 200 * time.Millisecond
	// Generous next to responseTimeoutTest, so a slow runner does not fail.
	responseTimeoutBound = 5 * time.Second
	// How long a call without a response timeout must stay blocked.
	silentServerWait = 500 * time.Millisecond
)

// Both openbgpd source types, built from one config.
var openbgpdSources = map[string]func(cfg *Config) sources.Source{
	"bgplgd": func(cfg *Config) sources.Source {
		return NewBgplgdSource(cfg)
	},
	"state-server": func(cfg *Config) sources.Source {
		return NewStateServerSource(cfg)
	},
}

// The requests checked on each source type: the neighbors list and the
// routes dump the store refreshes from.
var openbgpdCalls = map[string]func(ctx context.Context, src sources.Source) error{
	"AllRoutes": func(ctx context.Context, src sources.Source) error {
		_, err := src.AllRoutes(ctx)
		return err
	},
	"Neighbors": func(ctx context.Context, src sources.Source) error {
		_, err := src.Neighbors(ctx)
		return err
	},
}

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

func callInBackground(
	ctx context.Context,
	call func(ctx context.Context, src sources.Source) error,
	src sources.Source,
) chan error {
	errc := make(chan error, 1)
	go func() {
		errc <- call(ctx, src)
	}()
	return errc
}

func TestRequestsGiveUpOnSilentServerWithResponseTimeout(t *testing.T) {
	for sourceName, newSource := range openbgpdSources {
		for callName, call := range openbgpdCalls {
			t.Run(sourceName+"/"+callName, func(t *testing.T) {
				src := newSource(&Config{
					API:             silentServer(t),
					ResponseTimeout: responseTimeoutTest,
				})
				errc := callInBackground(context.Background(), call, src)
				select {
				case err := <-errc:
					var netErr net.Error
					if !errors.As(err, &netErr) || !netErr.Timeout() {
						t.Errorf("expected a timeout error, got %v", err)
					}
				case <-time.After(responseTimeoutBound):
					t.Fatalf("request still waiting after %s with a response timeout of %s",
						responseTimeoutBound, responseTimeoutTest)
				}
			})
		}
	}
}

func TestRequestsWaitOnSilentServerWithoutResponseTimeout(t *testing.T) {
	for sourceName, newSource := range openbgpdSources {
		for callName, call := range openbgpdCalls {
			t.Run(sourceName+"/"+callName, func(t *testing.T) {
				src := newSource(&Config{API: silentServer(t)})
				ctx, cancel := context.WithCancel(context.Background())
				errc := callInBackground(ctx, call, src)
				select {
				case err := <-errc:
					t.Fatalf("request ended without a response timeout: %v", err)
				case <-time.After(silentServerWait):
				}
				cancel()
				select {
				case err := <-errc:
					if !errors.Is(err, context.Canceled) {
						t.Errorf("expected the cancelled context to end the request, got %v", err)
					}
				case <-time.After(responseTimeoutBound):
					t.Fatal("request still waiting after its context was cancelled")
				}
			})
		}
	}
}

func TestRequestsToAnsweringServerWithResponseTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(res http.ResponseWriter, req *http.Request) {
			res.Header().Set("Content-Type", "application/json")
			fmt.Fprint(res, `{"neighbors": [], "rib": []}`)
		}))
	t.Cleanup(server.Close)

	for sourceName, newSource := range openbgpdSources {
		for callName, call := range openbgpdCalls {
			t.Run(sourceName+"/"+callName, func(t *testing.T) {
				src := newSource(&Config{
					API:             server.URL,
					ResponseTimeout: responseTimeoutTest,
				})
				if err := call(context.Background(), src); err != nil {
					t.Errorf("request to an answering server failed: %v", err)
				}
			})
		}
	}
}
