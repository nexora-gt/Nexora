FROM node:24-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/nexora ./cmd/nexora

FROM alpine:3.22
RUN apk add --no-cache ca-certificates git tzdata
COPY --from=build /out/nexora /usr/local/bin/nexora
RUN addgroup -S nexora && adduser -S -G nexora nexora \
    && mkdir -p /var/lib/nexora && chown -R nexora:nexora /var/lib/nexora
USER nexora
VOLUME ["/var/lib/nexora"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=5 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["nexora"]
