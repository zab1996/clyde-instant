# Clyde Instant: build with cgo (the Usenet yEnc decoder is C), run on a
# slim Debian with ffmpeg (ffprobe checks every file; ffmpeg repackages for
# browsers, never re-encodes).
FROM golang:1.26.11-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=1 go build -trimpath \
      -ldflags "-s -w -X github.com/zab1996/clyde-instant/internal/webui.AppVersion=${VERSION}" \
      -o /out/clyde-instant ./cmd/clyde-instant

FROM debian:trixie-slim
# Graphics drivers for converting video (Settings > Convert video with):
# Intel Quick Sync (iHD for Broadwell and newer, i965 for older chips) and
# AMD (Mesa) through VA-API. The full Intel drivers are in Debian non-free.
# Trixie, not bookworm: bookworm's Intel driver (23.1) predates Meteor
# Lake, Lunar Lake, Arrow Lake and Arc B-series, which it cannot open.
# NVIDIA's comes from the machine through the NVIDIA Container Toolkit.
# The Intel drivers exist only for x86-64: the arm64 image (Oracle Ampere,
# Raspberry Pi and the like) has Mesa and converts on the processor.
ARG TARGETARCH
RUN sed -i 's/^Components: main$/Components: main non-free/' /etc/apt/sources.list.d/debian.sources \
 && intel="" \
 && if [ "${TARGETARCH:-$(dpkg --print-architecture)}" = amd64 ]; then intel="intel-media-va-driver-non-free i965-va-driver-shaders"; fi \
 && apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg ca-certificates tzdata \
      $intel mesa-va-drivers vainfo \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/clyde-instant /usr/local/bin/clyde-instant
LABEL org.opencontainers.image.source="https://github.com/zab1996/clyde-instant" \
      org.opencontainers.image.description="On-demand media server for Plex apps with Clyde-style Versions"
VOLUME /data
EXPOSE 32450
ENTRYPOINT ["clyde-instant", "-data", "/data", "-catalog", "/data/catalog.json"]
