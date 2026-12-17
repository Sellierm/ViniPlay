# Stage 1: build the web frontend (TypeScript -> public/js/main.js). Node is only used here.
FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run check

# Stage 2: build the Go server (static binary, no cgo: modernc SQLite is pure Go).
FROM golang:1.26 AS builder
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN go build -trimpath -ldflags "-s -w" -o /out/viniplay ./cmd/viniplay

# ---

# Stage 3: runtime. Ubuntu so the NVIDIA container toolkit can inject CUDA bits;
# Jellyfin's ffmpeg brings NVENC / QSV / VA-API support. No Node.js anymore.
FROM ubuntu:24.04

ARG TARGETARCH

ENV NVIDIA_DRIVER_CAPABILITIES=all
ENV DEBIAN_FRONTEND=noninteractive
ENV LD_LIBRARY_PATH=/usr/lib/jellyfin-ffmpeg/lib

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
    curl \
    gnupg \
    ca-certificates \
    tzdata \
    mesa-va-drivers && \
    curl -s https://repo.jellyfin.org/ubuntu/jellyfin_team.gpg.key | gpg --dearmor | tee /usr/share/keyrings/jellyfin.gpg >/dev/null && \
    echo "deb [arch=${TARGETARCH} signed-by=/usr/share/keyrings/jellyfin.gpg] https://repo.jellyfin.org/ubuntu noble main" > /etc/apt/sources.list.d/jellyfin.list && \
    apt-get update && \
    apt-get install -y --no-install-recommends jellyfin-ffmpeg7 && \
    ln -s /usr/lib/jellyfin-ffmpeg/ffmpeg /usr/bin/ffmpeg && \
    ln -s /usr/lib/jellyfin-ffmpeg/ffprobe /usr/bin/ffprobe && \
    ln -s /usr/lib/jellyfin-ffmpeg/vainfo /usr/bin/vainfo && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /usr/src/app
# package.json only provides the version reported by /api/version.
COPY package.json ./
COPY public ./public
COPY --from=web /src/public/js ./public/js
COPY --from=builder /out/viniplay /usr/local/bin/viniplay

EXPOSE 8998

# Owned by uid 1000 so the container can run unprivileged (compose: user: "1000:1000");
# running as root still works.
RUN mkdir -p /data /dvr && chown 1000:1000 /data /dvr
VOLUME /data
VOLUME /dvr

# /healthz needs no login and checks the database. The port follows VINIPLAY_LISTEN (default :8998).
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
    CMD port="${VINIPLAY_LISTEN##*:}"; curl -fsS -o /dev/null "http://127.0.0.1:${port:-8998}/healthz" || exit 1

CMD [ "/usr/local/bin/viniplay" ]
