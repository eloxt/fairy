VERSION ?= $(shell tr -d '[:space:]' < VERSION)
COMMIT_SHA ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
UPDATE_FEED_BASE_URL ?=
UPDATE_CHANNEL ?=
UPDATE_ED25519_PUBKEY ?=
HOST_ARCH ?= $(shell go env GOARCH)

DESKTOP_LDFLAGS = -X github.com/eloxt/fairy/desktop/buildinfo.Version=$(VERSION) \
	-X github.com/eloxt/fairy/desktop/buildinfo.CommitSHA=$(COMMIT_SHA) \
	-X github.com/eloxt/fairy/desktop/buildinfo.BuildTime=$(BUILD_TIME) \
	-X github.com/eloxt/fairy/desktop/buildinfo.UpdateFeedBaseURL=$(UPDATE_FEED_BASE_URL) \
	-X github.com/eloxt/fairy/desktop/buildinfo.UpdateChannel=$(UPDATE_CHANNEL) \
	-X github.com/eloxt/fairy/desktop/buildinfo.UpdateEd25519PubKey=$(UPDATE_ED25519_PUBKEY)

DESKTOP_PROD_LDFLAGS = $(DESKTOP_LDFLAGS) \
	-X github.com/egoist/mygo.production=1 \
	-X github.com/egoist/mygo.packageName=Fairy \
	-X github.com/egoist/mygo.packageVersion=$(VERSION) \
	-X github.com/egoist/mygo.packageIdentifier=com.eloxt.fairy \
	$(if $(UPDATE_ED25519_PUBKEY),-X github.com/egoist/mygo.packageUpdateKey=$(UPDATE_ED25519_PUBKEY)) \
	$(if $(and $(UPDATE_FEED_BASE_URL),$(UPDATE_CHANNEL)),-X github.com/egoist/mygo.packageUpdateFeed=$(UPDATE_FEED_BASE_URL)/$(UPDATE_CHANNEL)/update-darwin-$(HOST_ARCH).json -X github.com/egoist/mygo.packageUpdateTarget=darwin-$(HOST_ARCH))

DESKTOP_WIN_PROD_LDFLAGS = -H=windowsgui $(DESKTOP_LDFLAGS) \
	-X github.com/egoist/mygo.production=1 \
	-X github.com/egoist/mygo.packageName=Fairy \
	-X github.com/egoist/mygo.packageVersion=$(VERSION) \
	-X github.com/egoist/mygo.packageIdentifier=com.eloxt.fairy \
	$(if $(UPDATE_ED25519_PUBKEY),-X github.com/egoist/mygo.packageUpdateKey=$(UPDATE_ED25519_PUBKEY)) \
	$(if $(and $(UPDATE_FEED_BASE_URL),$(UPDATE_CHANNEL)),-X github.com/egoist/mygo.packageUpdateFeed=$(UPDATE_FEED_BASE_URL)/$(UPDATE_CHANNEL)/update-windows-amd64.json -X github.com/egoist/mygo.packageUpdateTarget=windows-amd64)

.PHONY: up down ps vet test test-race build run tidy desktop-icons desktop-vet desktop-test desktop-test-race desktop-build desktop-build-win desktop-bundle release-desktop release-desktop-dry-run release-tool-test

up:
	docker compose up -d

down:
	docker compose down

ps:
	docker compose ps

vet:
	go vet ./shared/... ./server/... ./desktop/...
	cd scripts/release-tool && GOWORK=off go vet ./...

test:
	go test -count=1 ./shared/... ./server/... ./desktop/...
	cd scripts/release-tool && GOWORK=off go test -count=1 ./...

test-race:
	go test -count=1 -race ./shared/... ./server/... ./desktop/...
	cd scripts/release-tool && GOWORK=off go test -count=1 -race ./...

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -o bin/fairy-server ./server/cmd/fairy-server
	CGO_ENABLED=0 go build -ldflags "$(DESKTOP_LDFLAGS)" -o bin/fairy-desktop ./desktop

desktop-icons:
	cd scripts/gen-icons && GOWORK=off go run . --repo ../..
	cd scripts/gen-icons && GOWORK=off go run . --repo ../.. --verify

desktop-vet:
	go vet ./desktop/...

desktop-test:
	go test -count=1 ./desktop/...

desktop-test-race:
	go test -count=1 -race ./desktop/...

desktop-build:
	mkdir -p bin
	CGO_ENABLED=0 go build -ldflags "$(DESKTOP_LDFLAGS)" -o bin/fairy-desktop ./desktop

desktop-build-win:
	mkdir -p bin
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -tags "mygo_updates,mygo_nowebview" -ldflags "$(DESKTOP_WIN_PROD_LDFLAGS)" -o bin/fairy-desktop.exe ./desktop

desktop-bundle:
	@rm -rf bin/Fairy.app
	@mkdir -p bin/Fairy.app/Contents/MacOS bin/Fairy.app/Contents/Resources
	CGO_ENABLED=0 go build -tags mygo_updates -ldflags "$(DESKTOP_PROD_LDFLAGS)" -o bin/Fairy.app/Contents/MacOS/Fairy ./desktop
	@printf '%s\n' \
		'<?xml version="1.0" encoding="UTF-8"?>' \
		'<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">' \
		'<plist version="1.0">' \
		'<dict>' \
		'  <key>CFBundleDevelopmentRegion</key>' \
		'  <string>zh_CN</string>' \
		'  <key>CFBundleDisplayName</key>' \
		'  <string>Fairy</string>' \
		'  <key>CFBundleExecutable</key>' \
		'  <string>Fairy</string>' \
		'  <key>CFBundleIconFile</key>' \
		'  <string>AppIcon</string>' \
		'  <key>CFBundleIdentifier</key>' \
		'  <string>com.eloxt.fairy</string>' \
		'  <key>CFBundleInfoDictionaryVersion</key>' \
		'  <string>6.0</string>' \
		'  <key>CFBundleName</key>' \
		'  <string>Fairy</string>' \
		'  <key>CFBundlePackageType</key>' \
		'  <string>APPL</string>' \
		'  <key>CFBundleShortVersionString</key>' \
		'  <string>$(VERSION)</string>' \
		'  <key>CFBundleVersion</key>' \
		'  <string>$(VERSION)</string>' \
		'  <key>LSMinimumSystemVersion</key>' \
		'  <string>13.0</string>' \
		'  <key>NSHighResolutionCapable</key>' \
		'  <true/>' \
		'  <key>NSHumanReadableCopyright</key>' \
		'  <string>Copyright © 2026 Fairy</string>' \
		'  <key>NSScreenCaptureUsageDescription</key>' \
		'  <string>Fairy 需要屏幕录制权限以便在你明确允许时查看当前屏幕内容。</string>' \
		'  <key>NSUserNotificationAlertStyle</key>' \
		'  <string>alert</string>' \
		'</dict>' \
		'</plist>' > bin/Fairy.app/Contents/Info.plist
	@test -f desktop/assets/icon.png || { echo "missing desktop/assets/icon.png"; exit 1; }
	@cp desktop/assets/icon.png bin/Fairy.app/Contents/Resources/AppIcon.png
	@if command -v sips >/dev/null 2>&1 && command -v iconutil >/dev/null 2>&1; then \
		set -e; \
		TMPDIR_ICON="$$(mktemp -d)"; \
		ICONSET="$$TMPDIR_ICON/AppIcon.iconset"; \
		mkdir -p "$$ICONSET"; \
		for sz in 16 32 128 256 512; do \
			sips -z $$sz $$sz desktop/assets/icon.png --out "$$ICONSET/icon_$${sz}x$${sz}.png" >/dev/null; \
			sz2=$$((sz * 2)); \
			sips -z $$sz2 $$sz2 desktop/assets/icon.png --out "$$ICONSET/icon_$${sz}x$${sz}@2x.png" >/dev/null; \
		done; \
		iconutil -c icns "$$ICONSET" -o bin/Fairy.app/Contents/Resources/AppIcon.icns; \
		rm -rf "$$TMPDIR_ICON"; \
		test -s bin/Fairy.app/Contents/Resources/AppIcon.icns; \
	fi
	@if command -v plutil >/dev/null 2>&1; then \
		plutil -lint bin/Fairy.app/Contents/Info.plist >/dev/null; \
	fi
	@if command -v codesign >/dev/null 2>&1; then \
		SIGN_ID="$${CODESIGN_IDENTITY:--}"; \
		if [ "$$SIGN_ID" = "-" ]; then \
			codesign --force --deep --sign "-" bin/Fairy.app; \
		else \
			codesign --force --deep --options runtime --sign "$$SIGN_ID" bin/Fairy.app; \
		fi; \
		codesign --verify --deep --strict bin/Fairy.app; \
	fi
	@echo "Built macOS bundle: bin/Fairy.app (version=$(VERSION), sign=$${CODESIGN_IDENTITY:--})"

release-desktop:
	./scripts/release-desktop.sh --version $(VERSION) --channel $${CHANNEL:-beta}

release-desktop-dry-run:
	./scripts/release-desktop.sh --version $(VERSION) --channel $${CHANNEL:-beta} --dry-run

release-tool-test:
	cd scripts/release-tool && GOWORK=off go test -count=1 -race ./...

run:
	cd server && go run ./cmd/fairy-server --mode=$${FAIRY_MODE:-all}

tidy:
	cd shared && go mod tidy
	cd server && go mod tidy
	cd desktop && go mod tidy

.PHONY: admin-web-dev admin-web-build macos-generate macos-test macos-build-universal macos-release-dryrun

admin-web-dev:
	cd web/admin && npm run dev

admin-web-build:
	cd web/admin && npm run build

macos-generate:
	cd macos && xcodegen generate

macos-test:
	cd macos && xcodegen generate && xcodebuild test -project FairyMac.xcodeproj -scheme FairyMac -destination 'platform=macOS'

macos-build-universal:
	cd macos && xcodegen generate && xcodebuild build -project FairyMac.xcodeproj -scheme FairyMac -configuration Release -destination 'generic/platform=macOS' ARCHS="arm64 x86_64" ONLY_ACTIVE_ARCH=NO CODE_SIGNING_ALLOWED=NO

macos-release-dryrun:
	./scripts/release-macos.sh --version "$(VERSION)" --channel "$${CHANNEL:-beta}" --dry-run
