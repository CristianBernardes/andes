# Andes: build em dois estágios (compila + testa, depois imagem enxuta).
#   make up      (ou: docker compose up -d --build)

FROM golang:1.27-alpine AS build
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN go vet ./... && go test ./... && \
    go build -trimpath -ldflags="-s -w" -o /out/andes ./cmd/andes

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata && adduser -D -H -u 10001 andes
WORKDIR /app
COPY --from=build /out/andes /app/andes
USER andes
# Porta e demais configurações vêm do .env (env_file do docker-compose).
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s \
  CMD wget -qO- "http://127.0.0.1:${PROXY_PORT}/health" >/dev/null || exit 1
ENTRYPOINT ["/app/andes"]
