package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/chigaji/platform-cli/internal/webhookauth"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "serve" {
		log.Fatal("usage: gitea-interceptor serve")
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	upstream, err := url.Parse(os.Getenv("UPSTREAM_URL"))
	if err != nil {
		return fmt.Errorf("invalid upstream URL")
	}
	secret, err := os.ReadFile(os.Getenv("SECRET_FILE"))
	if err != nil {
		return fmt.Errorf("read webhook secret")
	}
	defer wipe(secret)
	maxBody, err := strconv.ParseInt(os.Getenv("MAX_BODY_BYTES"), 10, 64)
	if err != nil {
		return fmt.Errorf("invalid maximum body size")
	}
	handler, err := webhookauth.New(webhookauth.Config{Upstream: upstream, ExpectedRepository: os.Getenv("EXPECTED_REPOSITORY"), ExpectedRef: os.Getenv("EXPECTED_REF"), Secret: secret, MaxBodyBytes: maxBody})
	if err != nil {
		return err
	}
	server := &http.Server{Addr: os.Getenv("LISTEN_ADDR"), Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	done := make(chan os.Signal, 1)
	signal.Notify(done, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-done
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = webhookauth.Shutdown(ctx, server)
	}()
	err = server.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
func wipe(value []byte) {
	for i := range value {
		value[i] = 0
	}
}
