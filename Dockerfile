# Clyde Instant: build with cgo (the Usenet yEnc decoder is C), run on a
# slim Debian with ffmpeg (ffprobe checks every file; ffmpeg repackages for
# browsers, never re-encodes).
FROM golang:1.26.11-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
# The key OpenSubtitles.com gave this app (optional): users then need only a login.
ARG OPENSUBTITLES_APP_KEY=
RUN CGO_ENABLED=1 go build -trimpath \
      -ldflags "-s -w -X github.com/zab1996/clyde-instant/internal/webui.AppVersion=${VERSION} -X github.com/zab1996/clyde-instant/internal/config.OpenSubtitlesAppKey=${OPENSUBTITLES_APP_KEY}" \
      -o /out/clyde-instant ./cmd/clyde-instant

FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/clyde-instant /usr/local/bin/clyde-instant
LABEL org.opencontainers.image.source="https://github.com/zab1996/clyde-instant" \
      org.opencontainers.image.description="On-demand media server for Plex apps with Clyde-style Versions"
VOLUME /data
EXPOSE 32450
ENTRYPOINT ["clyde-instant", "-data", "/data", "-catalog", "/data/catalog.json"]
