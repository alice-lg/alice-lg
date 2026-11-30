package sources

import (
	"net/http"
	"time"
)

// NewHTTPClient makes the client a source uses to query its route
// server. A response timeout above zero limits how long a request
// waits for the response headers; the body may then stream for as long
// as the request context allows. Zero keeps the default transport,
// which waits for the headers without a limit.
func NewHTTPClient(responseTimeout time.Duration) *http.Client {
	if responseTimeout <= 0 {
		return &http.Client{}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = responseTimeout
	return &http.Client{Transport: transport}
}
