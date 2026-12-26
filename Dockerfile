# Witter Writer: Go binary with the web UI embedded, plus ffmpeg.
# Compile natively and cross-compile for the target, so an arm64 image does not build Go under emulation.
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --create-home --uid 10001 app && mkdir /data /scratch && chown app /data /scratch
COPY --from=build /out/server /usr/local/bin/server
USER app
ENV DATA_DIR=/data LISTEN_ADDR=0.0.0.0:8080 TMPDIR=/scratch
VOLUME /data
EXPOSE 8080
# No curl in the image: the binary probes itself.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["server", "-healthcheck"]
ENTRYPOINT ["server", "-env", ""]
