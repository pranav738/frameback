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
	"mediaproc/internal/media"
	"mediaproc/internal/storage"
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
	inputDir := os.Getenv("MEDIA_INPUT_DIR")
	if inputDir == "" {
		inputDir = "./data/input"
	}
	outputDir := os.Getenv("MEDIA_OUTPUT_DIR")
	if outputDir == "" {
		outputDir = "./data/output"
	}
	objects, err := storage.FromEnv()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(inputDir, 0700); err != nil {
		return err
	}
	processor, err := media.NewFFmpeg(s, inputDir, outputDir)
	if err != nil {
		return err
	}

	processor.SetSourceStorage(objects)

	slog.Info("worker starting with FFmpeg", "slots", count, "poll_interval", interval)
	workers := &worker.Pool{
		Concurrency:  count,
		PollInterval: interval,
		Store:        s,
		Process:      processor.Process,
	}
	return workers.Run(ctx)
}
