-include .env
export

.PHONY: db storage migrate run worker test

db:
	docker compose up -d --wait postgres

storage:
	docker compose up -d --wait minio
	docker compose run --rm minio-init

migrate:
	docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U mediaproc -d mediaproc < migrations/001_initial.sql

run:
	go run ./cmd/api

worker:
	go run ./cmd/worker

test:
	go test ./...
