package webhookauth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestHandlerAuthenticatesAndForwardsPush(t *testing.T) {
	var calls int
	target, _ := url.Parse("http://eventlistener.default.svc:8080")
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("X-Gitea-Delivery") != "delivery-1" {
			t.Error("delivery header not forwarded")
		}
		return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})}
	secret := bytes.Repeat([]byte("s"), 32)
	h, err := New(Config{Upstream: target, ExpectedRepository: "payments/app-ledger", ExpectedRef: "refs/heads/main", Secret: secret, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"ref":"refs/heads/main","after":"0123456789abcdef0123456789abcdef01234567","repository":{"full_name":"payments/app-ledger"}}`)
	req := httptest.NewRequest(http.MethodPost, "/hooks/payments/ledger", bytes.NewReader(body))
	req.Header.Set("X-Gitea-Event", "push")
	req.Header.Set("X-Gitea-Delivery", "delivery-1")
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	req.Header.Set("X-Gitea-Signature", hex.EncodeToString(mac.Sum(nil)))
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusAccepted || calls != 1 {
		t.Fatalf("status=%d calls=%d", res.Code, calls)
	}
	req.Header.Set("X-Gitea-Signature", hex.EncodeToString(bytes.Repeat([]byte{0}, sha256.Size)))
	res = httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized || calls != 1 {
		t.Fatalf("invalid signature status=%d calls=%d", res.Code, calls)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHandlerRejectsOversize(t *testing.T) {
	target, _ := url.Parse("http://eventlistener.default.svc:8080")
	h, err := New(Config{Upstream: target, ExpectedRepository: "payments/app-ledger", ExpectedRef: "refs/heads/main", Secret: bytes.Repeat([]byte("s"), 32), MaxBodyBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(bytes.Repeat([]byte("x"), 9)))
	req.Header.Set("X-Gitea-Event", "push")
	req.Header.Set("X-Gitea-Delivery", "d")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d", res.Code)
	}
}

func TestHandlerRejectsSignedWrongRepository(t *testing.T) {
	target, _ := url.Parse("http://eventlistener.default.svc:8080")
	secret := bytes.Repeat([]byte("s"), 32)
	h, err := New(Config{Upstream: target, ExpectedRepository: "payments/app-ledger", ExpectedRef: "refs/heads/main", Secret: secret, Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { t.Fatal("must not forward"); return nil, nil })}})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"ref":"refs/heads/main","after":"0123456789abcdef0123456789abcdef01234567","repository":{"full_name":"other/app"}}`)
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	req.Header.Set("X-Gitea-Event", "push")
	req.Header.Set("X-Gitea-Delivery", "d")
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	req.Header.Set("X-Gitea-Signature", hex.EncodeToString(mac.Sum(nil)))
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", res.Code)
	}
}
