.PHONY: up down ps vet test test-race build run tidy desktop-vet desktop-test desktop-test-race desktop-build desktop-build-win desktop-bundle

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

desktop-bundle:
	@rm -rf bin/Fairy.app
	@mkdir -p bin/Fairy.app/Contents/MacOS bin/Fairy.app/Contents/Resources
	CGO_ENABLED=0 go build -o bin/Fairy.app/Contents/MacOS/Fairy ./desktop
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
		'  <string>1.0.0</string>' \
		'  <key>CFBundleVersion</key>' \
		'  <string>1.0.0</string>' \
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
	@if [ -f desktop/assets/icon.png ]; then \
		cp desktop/assets/icon.png bin/Fairy.app/Contents/Resources/AppIcon.png; \
		if command -v sips >/dev/null 2>&1 && command -v iconutil >/dev/null 2>&1; then \
			ICONSET="$$(mktemp -d)/AppIcon.iconset"; \
			mkdir -p "$$ICONSET"; \
			for sz in 16 32 128 256 512; do \
				sips -z $$sz $$sz desktop/assets/icon.png --out "$$ICONSET/icon_$${sz}x$${sz}.png" >/dev/null 2>&1 || true; \
				sz2=$$((sz * 2)); \
				sips -z $$sz2 $$sz2 desktop/assets/icon.png --out "$$ICONSET/icon_$${sz}x$${sz}@2x.png" >/dev/null 2>&1 || true; \
			done; \
			iconutil -c icns "$$ICONSET" -o bin/Fairy.app/Contents/Resources/AppIcon.icns >/dev/null 2>&1 || true; \
			rm -rf "$$(dirname "$$ICONSET")"; \
		fi; \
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
	@echo "Built macOS bundle: bin/Fairy.app (sign=$${CODESIGN_IDENTITY:--})"

run:
	cd server && go run ./cmd/fairy-server --mode=$${FAIRY_MODE:-all}

tidy:
	cd shared && go mod tidy
	cd server && go mod tidy
	cd desktop && go mod tidy
