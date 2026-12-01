package birdwatcher

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	retryCancelAfter  = 50 * time.Millisecond
	retryCancelBound  = 500 * time.Millisecond
	retryAPIMeta      = `"api": {"Version": "2.2.4", "result_from_cache": false, "cache_status": {"cached_at": {"date": "2026-11-23T00:00:00Z"}}}, "ttl": "2026-11-23T00:05:00Z"`
	retryServerTime   = "2006-01-02T15:04:05.999999999Z07:00"
	retryLimitedPath  = "/routes/filtered/R192_0_2_2"
	retryRoutesFormat = `{%s, "routes": [{"network": %q, "gateway": %q}]}`
)

// A retry answer is the status, and the Retry-After header when set.
type retryAnswer struct {
	code       int
	retryAfter string
}

// A birdwatcher that gives the answers in turn, repeating the last
// one, and counts the requests.
type retryServer struct {
	mu       sync.Mutex
	answers  []retryAnswer
	requests int
}

func (s *retryServer) ServeHTTP(res http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	answer := s.answers[min(s.requests, len(s.answers)-1)]
	s.requests++
	s.mu.Unlock()
	if answer.retryAfter != "" {
		res.Header().Set("Retry-After", answer.retryAfter)
	}
	res.WriteHeader(answer.code)
	if answer.code == http.StatusOK {
		fmt.Fprintf(res, "{%s}", retryAPIMeta)
	}
}

func (s *retryServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Waits between attempts return at once in the tests of this
// package; the context test puts the real wait back.
func TestMain(m *testing.M) {
	retrySleep = func(ctx context.Context, _ time.Duration) error {
		return ctx.Err()
	}
	os.Exit(m.Run())
}

// recordRetryWaits replaces the wait between attempts with one that
// records the wait and returns at once.
func recordRetryWaits(t *testing.T) *[]time.Duration {
	t.Helper()
	waits := &[]time.Duration{}
	mu := &sync.Mutex{}
	sleep := retrySleep
	retrySleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		*waits = append(*waits, d)
		mu.Unlock()
		return ctx.Err()
	}
	t.Cleanup(func() { retrySleep = sleep })
	return waits
}

func TestGetEndpointRetriesTooManyRequests(t *testing.T) {
	limited := retryAnswer{code: http.StatusTooManyRequests}
	answered := retryAnswer{code: http.StatusOK}
	cases := []struct {
		name         string
		answers      []retryAnswer
		wantStatus   int
		wantRequests int
		// The wait after each attempt as low and high bounds.
		wantWaits [][2]time.Duration
	}{
		{
			name:         "200 at once",
			answers:      []retryAnswer{answered},
			wantStatus:   http.StatusOK,
			wantRequests: 1,
		},
		{
			name:         "429 twice then 200",
			answers:      []retryAnswer{limited, limited, answered},
			wantStatus:   http.StatusOK,
			wantRequests: 3,
			wantWaits: [][2]time.Duration{
				{time.Second, 1500 * time.Millisecond},
				{2 * time.Second, 3 * time.Second},
			},
		},
		{
			name:         "429 on every attempt",
			answers:      []retryAnswer{limited},
			wantStatus:   http.StatusTooManyRequests,
			wantRequests: retryAttemptsMax,
			wantWaits: [][2]time.Duration{
				{time.Second, 1500 * time.Millisecond},
				{2 * time.Second, 3 * time.Second},
				{4 * time.Second, 6 * time.Second},
				{8 * time.Second, 12 * time.Second},
			},
		},
		{
			name: "429 with Retry-After of 3 seconds",
			answers: []retryAnswer{
				{code: http.StatusTooManyRequests, retryAfter: "3"},
				answered,
			},
			wantStatus:   http.StatusOK,
			wantRequests: 2,
			wantWaits:    [][2]time.Duration{{3 * time.Second, 3 * time.Second}},
		},
		{
			name: "429 with Retry-After over a minute",
			answers: []retryAnswer{
				{code: http.StatusTooManyRequests, retryAfter: "3600"},
				answered,
			},
			wantStatus:   http.StatusOK,
			wantRequests: 2,
			wantWaits:    [][2]time.Duration{{time.Second, 1500 * time.Millisecond}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			waits := recordRetryWaits(t)
			server := &retryServer{answers: tc.answers}
			api := httptest.NewServer(server)
			t.Cleanup(api.Close)

			res, err := NewClient(api.URL).GetEndpoint(context.Background(), "/status")
			if err != nil {
				t.Fatalf("expected an answer, got error: %v", err)
			}
			res.Body.Close()

			if res.StatusCode != tc.wantStatus {
				t.Errorf("expected status %d, got %d", tc.wantStatus, res.StatusCode)
			}
			if got := server.count(); got != tc.wantRequests {
				t.Errorf("expected %d requests, got %d", tc.wantRequests, got)
			}
			if len(*waits) != len(tc.wantWaits) {
				t.Fatalf("expected %d waits, got %v", len(tc.wantWaits), *waits)
			}
			for i, wait := range *waits {
				low, high := tc.wantWaits[i][0], tc.wantWaits[i][1]
				if wait < low || wait > high {
					t.Errorf("expected wait %d between %v and %v, got %v", i+1, low, high, wait)
				}
			}
		})
	}
}

func TestGetEndpointRetryEndsWithContext(t *testing.T) {
	sleep := retrySleep
	retrySleep = sleepContext
	t.Cleanup(func() { retrySleep = sleep })
	server := &retryServer{answers: []retryAnswer{{code: http.StatusTooManyRequests}}}
	api := httptest.NewServer(server)
	t.Cleanup(api.Close)
	ctx, cancel := context.WithTimeout(context.Background(), retryCancelAfter)
	defer cancel()

	start := time.Now()
	res, err := NewClient(api.URL).GetEndpoint(ctx, "/status")
	elapsed := time.Since(start)

	if res != nil {
		res.Body.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("expected the context error, got: %v", err)
	}
	if elapsed > retryCancelBound {
		t.Errorf("expected a return within %v of the context ending, took %v", retryCancelBound, elapsed)
	}
	if got := server.count(); got != 1 {
		t.Errorf("expected no request after the context ended, got %d requests", got)
	}
}

// A multi table birdwatcher with two BGP protocols. The filtered
// routes of one answer 429 the first time.
type retryDumpServer struct {
	mu      sync.Mutex
	limited bool
}

func (s *retryDumpServer) ServeHTTP(res http.ResponseWriter, req *http.Request) {
	routes := map[string][2]string{
		"/routes/filtered/R192_0_2_1": {"203.0.113.0/25", "192.0.2.1"},
		retryLimitedPath:              {"203.0.113.128/25", "192.0.2.2"},
		"/routes/table/master4":       {"198.51.100.0/24", "192.0.2.1"},
	}
	s.mu.Lock()
	limit := req.URL.Path == retryLimitedPath && !s.limited
	if limit {
		s.limited = true
	}
	s.mu.Unlock()
	if limit {
		res.WriteHeader(http.StatusTooManyRequests)
		return
	}
	switch {
	case req.URL.Path == "/protocols":
		fmt.Fprintf(res, `{%s, "protocols": {
			"R192_0_2_1": {"bird_protocol": "BGP", "neighbor_address": "192.0.2.1", "table": "T192_0_2_1"},
			"R192_0_2_2": {"bird_protocol": "BGP", "neighbor_address": "192.0.2.2", "table": "T192_0_2_2"}}}`,
			retryAPIMeta)
	case strings.HasPrefix(req.URL.Path, "/routes/pipe/filtered"):
		fmt.Fprintf(res, `{%s, "routes": []}`, retryAPIMeta)
	default:
		route, ok := routes[req.URL.Path]
		if !ok {
			http.NotFound(res, req)
			return
		}
		fmt.Fprintf(res, retryRoutesFormat, retryAPIMeta, route[0], route[1])
	}
}

func TestMultiTableAllRoutesRetriesTooManyRequests(t *testing.T) {
	waits := recordRetryWaits(t)
	api := httptest.NewServer(&retryDumpServer{})
	t.Cleanup(api.Close)
	src := NewBirdwatcher(Config{
		API:        api.URL,
		MainTable:  "master4",
		ServerTime: retryServerTime,
		Type:       "multi_table",
	})

	res, err := src.AllRoutes(context.Background())
	if err != nil {
		t.Fatalf("expected a routes dump, got error: %v", err)
	}

	if len(res.Imported) != 1 {
		t.Errorf("expected 1 imported route, got %d", len(res.Imported))
	}
	if len(res.Filtered) != 2 {
		t.Errorf("expected the filtered routes of both protocols, got %d routes", len(res.Filtered))
	}
	if len(*waits) != 1 {
		t.Errorf("expected one wait for the 429, got %v", *waits)
	}
}
