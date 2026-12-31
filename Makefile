.PHONY: build app tarball build-service test frontend

VERSION ?= $(shell git describe --tags --exact-match 2>/dev/null)
export VERSION

# On macOS the program would otherwise need the build computer's version.
# packaging/macos/Info.plist names the same one.
ifeq ($(shell uname),Darwin)
export CGO_CFLAGS := -O2 -g -mmacosx-version-min=13.0
export CGO_LDFLAGS := -O2 -g -mmacosx-version-min=13.0
endif

# SQLite has its full-text search only with the tag.
TAGS := -tags sqlite_fts5
build: TAGS := -tags frontend,sqlite_fts5
build: frontend

frontend:
	npm --prefix web run build

LDFLAGS := -s -w -X github.com/TKrisee/slop-machine/internal/server.Version=$$VERSION
build build-service:
	go build $(TAGS) -trimpath -ldflags "$(LDFLAGS)" -o bin/slop-machine$(shell go env GOEXE) ./cmd/slop-machine

ifeq ($(OS),Windows_NT)
# app builds the download for Windows: with its logo and without a console window.
app: frontend
	windres -I packaging/windows packaging/windows/app.rc cmd/slop-machine/app_windows.syso
	go build -tags frontend,sqlite_fts5 -trimpath -ldflags "$(LDFLAGS) -H windowsgui" -o "bin/Slop Machine.exe" ./cmd/slop-machine
	rm cmd/slop-machine/app_windows.syso
	powershell -NoProfile -Command "Compress-Archive -Force 'bin/Slop Machine.exe', LICENSE, THIRD_PARTY_NOTICES.md 'bin/slop-machine-$(or $(VERSION),development)-windows-$(shell go env GOARCH).zip'"
else
# app packs the last build as a Mac app. SIGN names a signing identity.
APP := bin/Slop Machine.app
app:
	rm -rf "$(APP)"
	mkdir -p "$(APP)/Contents/MacOS" "$(APP)/Contents/Resources"
	cp bin/slop-machine packaging/macos/open "$(APP)/Contents/MacOS/"
	cp packaging/macos/icon.icns LICENSE THIRD_PARTY_NOTICES.md "$(APP)/Contents/Resources/"
	cp packaging/macos/Info.plist "$(APP)/Contents/"
	plutil -replace CFBundleShortVersionString -string "$(or $(VERSION:v%=%),0)" "$(APP)/Contents/Info.plist"
	codesign --force --options runtime --sign "$(or $(SIGN),-)" "$(APP)/Contents/MacOS/slop-machine"
	codesign --force --options runtime --sign "$(or $(SIGN),-)" "$(APP)"
endif

# tarball packs the last build as the download for Linux.
tarball:
	tar -czf "bin/slop-machine-$(or $(VERSION),development)-linux-$(shell go env GOARCH).tar.gz" --transform 's|.*/||;s|^|slop-machine/|' --owner=0 --group=0 \
		bin/slop-machine packaging/linux/open web/src/logo.svg LICENSE THIRD_PARTY_NOTICES.md

test:
	go test $(TAGS) ./...
	npm --prefix web test
