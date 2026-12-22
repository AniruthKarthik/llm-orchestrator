package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/config"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		return err
	}
	// Configure structured logging after loading the environment.
	logLevel := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "debug" {
		logLevel = slog.LevelDebug
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel}))
	slog.SetDefault(logger)
	slog.Info("llm-orchestrator starting")

	listener, err := net.Listen("tcp", net.JoinHostPort(cfg.Server.Host, strings.TrimPrefix(cfg.Server.Port, ":")))
	if err != nil {
		return fmt.Errorf("bind HTTP listener: %w", err)
	}
	defer func() {
		_ = listener.Close()
	}()
	service, err := openService(cfg)
	if err != nil {
		return err
	}
	defer func() {
		_ = service.close(context.Background())
	}()

	httpServer := &http.Server{
		Addr:         net.JoinHostPort(cfg.Server.Host, strings.TrimPrefix(cfg.Server.Port, ":")),
		Handler:      service.handler,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 60 * time.Second, // longer for streaming responses
		IdleTimeout:  120 * time.Second,
	}

	if err := service.activate(); err != nil {
		return err
	}
	// 8. Start HTTP server in background
	serverErr := make(chan error, 1)
	go func() {
		slog.Info("HTTP server listening", "addr", httpServer.Addr)
		if err := httpServer.Serve(listener); err != nil && err != http.ErrServerClosed {
			serverErr <- err
		}
	}()

	// 9. Graceful shutdown on SIGINT / SIGTERM
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)

	var serveErr error
	select {
	case err := <-serverErr:
		serveErr = fmt.Errorf("serve HTTP: %w", err)
	case sig := <-quit:
		slog.Info("shutdown signal received", "signal", sig.String())
	}

	slog.Info("shutting down gracefully (30s timeout)...")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	service.beginShutdown()
	httpErr := httpServer.Shutdown(ctx)
	if httpErr != nil {
		httpErr = errors.Join(httpErr, httpServer.Close())
	}
	return errors.Join(serveErr, httpErr, service.close(ctx))
}
