package httpclient

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type scriptedTransport func(*http.Request) (*http.Response, error)

func (f scriptedTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func retryResponse(status int) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}
}

func TestNewRejectsPlainHTTPByDefault(t *testing.T) {
	_, err := New("http://service.test", "", time.Second, false)
	if err == nil || !strings.Contains(err.Error(), "must use HTTPS") {
		t.Fatalf("New() error = %v, want HTTPS requirement", err)
	}
}

func TestNewAllowsExplicitDevelopmentHTTP(t *testing.T) {
	client, err := New("http://service.test", "", time.Second, true)
	if err != nil || client == nil {
		t.Fatalf("New() client=%v error=%v", client, err)
	}
}

func TestWithReadRetriesOnlyReplaySafeMethods(t *testing.T) {
	reads := 0
	c := WithReadRetries(&http.Client{Transport: scriptedTransport(func(r *http.Request) (*http.Response, error) {
		reads++
		if reads < 3 {
			return retryResponse(http.StatusBadGateway), nil
		}
		return retryResponse(http.StatusOK), nil
	})})
	req, _ := http.NewRequest(http.MethodGet, "https://service.test", nil)
	resp, err := c.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK || reads != 3 {
		t.Fatalf("response=%v error=%v reads=%d", resp, err, reads)
	}
	_ = resp.Body.Close()
	writes := 0
	c = WithReadRetries(&http.Client{Transport: scriptedTransport(func(r *http.Request) (*http.Response, error) {
		writes++
		return retryResponse(http.StatusBadGateway), nil
	})})
	req, _ = http.NewRequest(http.MethodPost, "https://service.test", strings.NewReader("x"))
	resp, err = c.Do(req)
	if err != nil || resp.StatusCode != http.StatusBadGateway || writes != 1 {
		t.Fatalf("response=%v error=%v writes=%d", resp, err, writes)
	}
	_ = resp.Body.Close()
}
