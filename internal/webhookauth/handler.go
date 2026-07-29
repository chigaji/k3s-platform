// Package webhookauth authenticates and constrains Gitea push webhooks before
// proxying them to a service-local Tekton EventListener.
package webhookauth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	commitPattern   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	deliveryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

type Config struct {
	Upstream           *url.URL
	ExpectedRepository string
	ExpectedRef        string
	Secret             []byte
	MaxBodyBytes       int64
	Client             *http.Client
}

type Handler struct {
	upstream        *url.URL
	repository, ref string
	secret          []byte
	maxBody         int64
	client          *http.Client
}

func New(config Config) (*Handler, error) {
	if config.Upstream == nil || config.Upstream.Scheme != "http" || config.Upstream.Host == "" || config.Upstream.User != nil || config.Upstream.RawQuery != "" || config.Upstream.Fragment != "" {
		return nil, fmt.Errorf("fixed cluster-local HTTP upstream is required")
	}
	if config.ExpectedRepository == "" || config.ExpectedRef != "refs/heads/main" || len(config.Secret) < 32 {
		return nil, fmt.Errorf("repository, main ref, and 32-byte secret are required")
	}
	if config.MaxBodyBytes <= 0 {
		config.MaxBodyBytes = 1 << 20
	}
	if config.Client == nil {
		config.Client = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &Handler{upstream: config.Upstream, repository: config.ExpectedRepository, ref: config.ExpectedRef, secret: append([]byte(nil), config.Secret...), maxBody: config.MaxBodyBytes, client: config.Client}, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("X-Gitea-Event") != "push" || !deliveryPattern.MatchString(r.Header.Get("X-Gitea-Delivery")) {
		http.Error(w, "unauthorized webhook", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, h.maxBody+1))
	if err != nil || int64(len(body)) > h.maxBody {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	expected := hmac.New(sha256.New, h.secret)
	_, _ = expected.Write(body)
	provided, err := hex.DecodeString(strings.TrimSpace(r.Header.Get("X-Gitea-Signature")))
	if err != nil || !hmac.Equal(provided, expected.Sum(nil)) {
		http.Error(w, "unauthorized webhook", http.StatusUnauthorized)
		return
	}
	var payload struct {
		Ref, After string
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Repository.FullName != h.repository || payload.Ref != h.ref || !commitPattern.MatchString(payload.After) {
		http.Error(w, "webhook payload rejected", http.StatusBadRequest)
		return
	}
	target := *h.upstream
	if target.Path == "" {
		target.Path = "/"
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, "upstream request failed", http.StatusBadGateway)
		return
	}
	copyHeaders(req.Header, r.Header)
	resp, err := h.client.Do(req)
	if err != nil {
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, h.maxBody))
}

func copyHeaders(dst, src http.Header) {
	for key, values := range src {
		switch strings.ToLower(key) {
		case "connection", "proxy-connection", "keep-alive", "transfer-encoding", "upgrade":
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func Shutdown(ctx context.Context, server *http.Server) error { return server.Shutdown(ctx) }
