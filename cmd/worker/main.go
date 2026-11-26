package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"mediaproc/internal/store"
	"mediaproc/internal/worker"
)

func main() {
	if err := run(); err != nil {
		slog.Error("worker stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is required; see .env.example")
	}
	count := 3
	if value := os.Getenv("WORKER_COUNT"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			return fmt.Errorf("WORKER_COUNT must be a positive integer")
		}
		count = n
	}
	interval := time.Second
	if value := os.Getenv("WORKER_POLL_INTERVAL"); value != "" {
		d, err := time.ParseDuration(value)
		if err != nil || d <= 0 {
			return fmt.Errorf("WORKER_POLL_INTERVAL must be a positive duration, such as 1s")
		}
		interval = d
	}

	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	startup, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = pool.Ping(startup)
	cancel()
	if err != nil {
		return err
	}
	s := &store.Store{Pool: pool}

	slog.Info("worker starting with fake processor", "slots", count, "poll_interval", interval)
	workers := &worker.Pool{
		Concurrency:  count,
		PollInterval: interval,
		Store:        s,
		Process:      worker.FakeProcess,
	}
	return workers.Run(ctx)
}
