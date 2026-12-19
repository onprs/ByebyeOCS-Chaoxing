# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG SECRETFONT_EXTERNAL=0
RUN set -eu; \
    TAGS=""; \
    if [ "$SECRETFONT_EXTERNAL" = "1" ]; then TAGS="-tags secretfont_external"; fi; \
    CGO_ENABLED=0 go build $TAGS -trimpath -ldflags="-s -w" -o /out/chaoxing-bridge ./cmd/chaoxing-bridge

FROM alpine:3.21
RUN apk add --no-cache ca-certificates && adduser -D -u 10001 chaoxing
COPY --from=builder /out/chaoxing-bridge /usr/local/bin/chaoxing-bridge

USER chaoxing
EXPOSE 18765

# 监听 0.0.0.0 时必须通过环境变量 CHAOXING_BRIDGE_TOKEN 或参数 --token 配置访问令牌。
ENTRYPOINT ["/usr/local/bin/chaoxing-bridge"]
CMD ["serve", "--listen", "0.0.0.0:18765"]
