FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS backend-builder
WORKDIR /app/backend
COPY backend/go.mod backend/go.sum* ./
RUN go mod download
COPY backend/. .
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags="-s -w" -o /app/server ./cmd/server

FROM --platform=$BUILDPLATFORM node:20-bookworm-slim AS frontend-builder
WORKDIR /app/frontend
COPY frontend/package*.json ./
RUN npm install
COPY frontend/. .
RUN npm run build

FROM debian:bookworm-slim
ENV TZ=Asia/Taipei
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
    ffmpeg curl ca-certificates fontconfig tzdata \
    fonts-dejavu-core \
    fonts-liberation \
    fonts-freefont-ttf \
    fonts-cantarell fonts-roboto \
    fonts-noto-core fonts-noto-color-emoji \
    fonts-hack fonts-firacode fonts-jetbrains-mono fonts-inconsolata \
    fonts-noto-cjk \
    fonts-arphic-ukai fonts-arphic-uming \
    fonts-wqy-zenhei fonts-wqy-microhei \
    fonts-font-awesome && \
    ln -snf /usr/share/zoneinfo/$TZ /etc/localtime && echo $TZ > /etc/timezone && \
    rm -rf /var/lib/apt/lists/*
ENV PORT=8080
ENV STORAGE_PATH=/data
ENV BGM_PATH=/assets/bgm
ENV AZURE_TTS_KEY=
ENV AZURE_TTS_REGION=
ENV GEMINI_API_KEY=
ENV AI_MODEL=gemini-3.5-flash-lite
WORKDIR /app
COPY --from=backend-builder /app/server /app/server
COPY --from=frontend-builder /app/frontend/dist /app/public
COPY frontend/swagger.html /app/public/swagger.html
COPY docs /app/docs
COPY assets /assets
COPY backend/entrypoint.sh /app/entrypoint.sh
RUN chmod +x /app/entrypoint.sh
VOLUME ["/data"]
EXPOSE 8080
CMD ["/app/entrypoint.sh"]
