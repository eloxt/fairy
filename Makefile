.PHONY: up down ps vet test test-race build run tidy desktop-vet desktop-test desktop-test-race desktop-build desktop-build-win

up:
	docker compose up -d

down:
	docker compose down

ps:
	docker compose ps

vet:
	go vet ./shared/... ./server/... ./desktop/...

test:
	go test -count=1 ./shared/... ./server/... ./desktop/...

test-race:
	go test -count=1 -race ./shared/... ./server/... ./desktop/...

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -o bin/fairy-server ./server/cmd/fairy-server
	CGO_ENABLED=0 go build -o bin/fairy-desktop ./desktop

desktop-vet:
	go vet ./desktop/...

desktop-test:
	go test -count=1 ./desktop/...

desktop-test-race:
	go test -count=1 -race ./desktop/...

desktop-build:
	mkdir -p bin
	CGO_ENABLED=0 go build -o bin/fairy-desktop ./desktop

desktop-build-win:
	mkdir -p bin
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -tags mygo_nowebview -o bin/fairy-desktop.exe ./desktop

run:
	cd server && go run ./cmd/fairy-server --mode=$${FAIRY_MODE:-all}

tidy:
	cd shared && go mod tidy
	cd server && go mod tidy
	cd desktop && go mod tidy
