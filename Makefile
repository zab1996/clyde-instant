VERSION ?= dev
LDFLAGS := -s -w -X github.com/zab1996/clyde-instant/internal/webui.AppVersion=$(VERSION) \
	-X github.com/zab1996/clyde-instant/internal/config.OpenSubtitlesAppKey=$(OPENSUBTITLES_APP_KEY)

.PHONY: build test check preview image

build:
	CGO_ENABLED=1 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/clyde-instant ./cmd/clyde-instant

test:
	go test ./...

# Run before a commit: format, vet (both builds) and the tests with the race
# detector (the ranking tests are too slow under it).
check:
	@test -z "$$(gofmt -l cmd internal)" || { gofmt -l cmd internal; exit 1; }
	go vet ./...
	go vet -tags uipreview ./...
	go test -race $$(go list ./... | grep -v internal/rank)
	go test ./internal/rank

# The web UI with sample data and no sign-in.
preview:
	go run -tags uipreview ./cmd/uipreview

image:
	docker build --build-arg VERSION=$(VERSION) --build-arg OPENSUBTITLES_APP_KEY=$(OPENSUBTITLES_APP_KEY) -t ghcr.io/zab1996/clyde-instant:$(VERSION) .
