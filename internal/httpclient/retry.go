package httpclient

import (
	"io"
	"net/http"
	"time"
)

// WithReadRetries adds two bounded retries for transient, replay-safe reads.
// Mutating calls are deliberately not replayed because their outcome may be
// ambiguous; ensure operations re-read on the next reconciliation instead.
func WithReadRetries(client *http.Client) *http.Client {
	copy := *client
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	copy.Transport = retryTransport{base: base}
	return &copy
}

type retryTransport struct{ base http.RoundTripper }

func (t retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return t.base.RoundTrip(req)
	}
	var resp *http.Response
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(time.Duration(attempt) * 50 * time.Millisecond)
			select {
			case <-req.Context().Done():
				timer.Stop()
				return nil, req.Context().Err()
			case <-timer.C:
			}
		}
		resp, err = t.base.RoundTrip(req.Clone(req.Context()))
		if err == nil && (resp.StatusCode < 500 || resp.StatusCode > 504) && resp.StatusCode != http.StatusTooManyRequests {
			return resp, nil
		}
		if attempt == 2 {
			return resp, err
		}
		if resp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
		}
	}
	return resp, err
}
