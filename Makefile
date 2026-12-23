.PHONY: up down ps vet test test-race build run tidy

up:
	docker compose up -d

down:
	docker compose down

ps:
	docker compose ps

vet:
	go vet ./shared/... ./server/...

test:
	go test -v ./shared/... ./server/...

test-race:
	go test -race -v ./shared/... ./server/...

build:
	mkdir -p bin
	cd server && go build -o ../bin/fairy-server ./cmd/fairy-server

run:
	cd server && go run ./cmd/fairy-server --mode=$${FAIRY_MODE:-all}

tidy:
	cd shared && go mod tidy
	cd server && go mod tidy
