package birdwatcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	answerAPIMeta = `"api": {"Version": "2.2.4", "result_from_cache": false,
		"cache_status": {"cached_at": {"date": "2026-11-23T00:00:00Z"}}},
		"ttl": "2026-11-23T00:05:00Z"`
	answerProtocols = `"protocols": {
		"R192_0_2_1": {"bird_protocol": "BGP", "neighbor_address": "192.0.2.1", "table": "T192_0_2_1"}}`
	answerRoutes     = `"routes": [{"network": "203.0.113.0/24", "gateway": "192.0.2.1"}]`
	answerServerTime = "2006-01-02T15:04:05.999999999Z07:00"

	// The body birdwatcher sends with a 500 when a birdc run fails.
	answerBirdError = `{"error": "bird unreachable"}`
	// The body birdwatcher sends with a 403 for a client it does not allow.
	answerAccessDenied = "192.0.2.10 is not allowed to access this service\n"
)

// An answer of the fake birdwatcher: a status code and a body.
type answer struct {
	code int
	body string
}

// A fake birdwatcher that answers every path with one route, and
// the paths in failing with their answer.
type answerServer struct {
	failing map[string]answer
}

func (s *answerServer) ServeHTTP(res http.ResponseWriter, req *http.Request) {
	if a, ok := s.failing[req.URL.Path]; ok {
		res.WriteHeader(a.code)
		fmt.Fprint(res, a.body)
		return
	}
	res.Header().Set("Content-Type", "application/json")
	switch {
	case req.URL.Path == "/protocols":
		fmt.Fprintf(res, "{%s, %s}", answerAPIMeta, answerProtocols)
	case strings.HasPrefix(req.URL.Path, "/routes/pipe/filtered"),
		strings.HasPrefix(req.URL.Path, "/routes/noexport/"):
		fmt.Fprintf(res, `{%s, "routes": []}`, answerAPIMeta)
	default:
		fmt.Fprintf(res, "{%s, %s}", answerAPIMeta, answerRoutes)
	}
}

func startAnswerServer(t *testing.T, failing map[string]answer) string {
	t.Helper()
	server := httptest.NewServer(&answerServer{failing: failing})
	t.Cleanup(server.Close)
	return server.URL
}

// answerClient returns the client of a source, so the test does not
// depend on the parameters of NewClient.
func answerClient(api string) *Client {
	src := NewBirdwatcher(Config{API: api, Type: "single_table"})
	return src.(*SingleTableBirdwatcher).client
}

// requireResponseError checks that err is a ResponseError with the
// status code and bird error text, naming the endpoint and not the API base.
func requireResponseError(
	t *testing.T,
	err error,
	api string,
	endpoint string,
	code int,
	birdError string,
) {
	t.Helper()
	resErr := &ResponseError{}
	if !errors.As(err, &resErr) {
		t.Fatalf("expected a ResponseError for status %d, got error: %v", code, err)
	}
	if resErr.StatusCode != code {
		t.Errorf("expected status code %d, got %d", code, resErr.StatusCode)
	}
	if resErr.BirdError != birdError {
		t.Errorf("expected bird error %q, got %q", birdError, resErr.BirdError)
	}
	msg := err.Error()
	if !strings.Contains(msg, fmt.Sprint(code)) || !strings.Contains(msg, endpoint) {
		t.Errorf("expected the error to name status %d and %s, got: %s", code, endpoint, msg)
	}
	if birdError != "" && !strings.Contains(msg, birdError) {
		t.Errorf("expected the error to carry %q, got: %s", birdError, msg)
	}
	if strings.Contains(msg, api) {
		t.Errorf("expected the error not to name the API base %s, got: %s", api, msg)
	}
}

func TestClientAnswersOutside2xx(t *testing.T) {
	const endpoint = "/status"
	cases := []struct {
		name      string
		answer    answer
		wantErr   bool
		birdError string
	}{
		{
			name:    "200 with a JSON body",
			answer:  answer{code: http.StatusOK, body: `{"status": {}}`},
			wantErr: false,
		},
		{
			name:    "203 with a JSON body",
			answer:  answer{code: http.StatusNonAuthoritativeInfo, body: `{"status": {}}`},
			wantErr: false,
		},
		{
			name:      "500 with the bird error body",
			answer:    answer{code: http.StatusInternalServerError, body: answerBirdError},
			wantErr:   true,
			birdError: "bird unreachable",
		},
		{
			name:    "429 with an empty body",
			answer:  answer{code: http.StatusTooManyRequests},
			wantErr: true,
		},
		{
			name:    "403 with a text body",
			answer:  answer{code: http.StatusForbidden, body: answerAccessDenied},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := startAnswerServer(t, map[string]answer{endpoint: tc.answer})
			client := answerClient(api)

			res, err := client.GetEndpoint(context.Background(), endpoint)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("GetEndpoint: expected no error, got: %v", err)
				}
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || string(body) != tc.answer.body {
					t.Errorf("GetEndpoint: expected body %q, got %q (error %v)", tc.answer.body, body, err)
				}
			} else {
				if res != nil {
					t.Errorf("GetEndpoint: expected no response with the error, got status %s", res.Status)
				}
				requireResponseError(t, err, api, endpoint, tc.answer.code, tc.birdError)
			}

			_, err = client.GetJSON(context.Background(), endpoint)
			if !tc.wantErr {
				if err != nil {
					t.Errorf("GetJSON: expected no error, got: %v", err)
				}
				return
			}
			requireResponseError(t, err, api, endpoint, tc.answer.code, tc.birdError)
		})
	}
}

// The single table source takes its routes dump from two requests.
func TestSingleTableAllRoutesAnswersOutside2xx(t *testing.T) {
	cases := []struct {
		name    string
		failing map[string]answer
		wantErr bool
	}{
		{name: "both tables answer"},
		{
			name: "main table answers 500",
			failing: map[string]answer{"/routes/table/master4": {
				code: http.StatusInternalServerError, body: answerBirdError}},
			wantErr: true,
		},
		{
			name: "main table answers 429",
			failing: map[string]answer{"/routes/table/master4": {
				code: http.StatusTooManyRequests}},
			wantErr: true,
		},
		{
			name: "filtered table answers 429",
			failing: map[string]answer{"/routes/table/master4/filtered": {
				code: http.StatusTooManyRequests}},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := NewBirdwatcher(Config{
				API:        startAnswerServer(t, tc.failing),
				MainTable:  "master4",
				ServerTime: answerServerTime,
				Type:       "single_table",
			})

			res, err := src.AllRoutes(context.Background())

			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got a dump of %d imported and %d filtered routes",
						len(res.Imported), len(res.Filtered))
				}
				return
			}
			if err != nil {
				t.Fatalf("expected the dump, got error: %v", err)
			}
			if len(res.Imported) != 1 || len(res.Filtered) != 1 {
				t.Errorf("expected 1 imported and 1 filtered route, got %d and %d",
					len(res.Imported), len(res.Filtered))
			}
		})
	}
}

// The multi table source takes all imported routes from the main table.
func TestMultiTableAllRoutesMainTableAnswersOutside2xx(t *testing.T) {
	cases := []struct {
		name    string
		failing map[string]answer
		wantErr bool
	}{
		{name: "main table answers"},
		{
			name: "main table answers 429",
			failing: map[string]answer{"/routes/table/master4": {
				code: http.StatusTooManyRequests}},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := NewBirdwatcher(Config{
				API:        startAnswerServer(t, tc.failing),
				MainTable:  "master4",
				ServerTime: answerServerTime,
				Type:       "multi_table",
			})

			res, err := src.AllRoutes(context.Background())

			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got a dump of %d imported and %d filtered routes",
						len(res.Imported), len(res.Filtered))
				}
				return
			}
			if err != nil {
				t.Fatalf("expected the dump, got error: %v", err)
			}
			if len(res.Imported) != 1 {
				t.Errorf("expected 1 imported route, got %d", len(res.Imported))
			}
		})
	}
}

// Routes not exported by a multi table source come from the pipe
// of the neighbor's table.
func TestMultiTableRoutesNotExportedAnswersOutside2xx(t *testing.T) {
	cases := []struct {
		name    string
		failing map[string]answer
		wantErr bool
	}{
		{name: "pipe answers"},
		{
			name: "pipe answers 500",
			failing: map[string]answer{"/routes/noexport/M192_0_2_1": {
				code: http.StatusInternalServerError, body: answerBirdError}},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := NewBirdwatcher(Config{
				API:                startAnswerServer(t, tc.failing),
				MainTable:          "master4",
				PeerTablePrefix:    "T",
				PipeProtocolPrefix: "M",
				ServerTime:         answerServerTime,
				Type:               "multi_table",
			})

			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("RoutesNotExported panicked: %v", r)
					}
				}()
				_, err = src.RoutesNotExported(context.Background(), "R192_0_2_1")
			}()

			if tc.wantErr && err == nil {
				t.Fatal("expected an error, got the routes")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("expected the routes, got error: %v", err)
			}
		})
	}
}
