# syntax=docker/dockerfile:1

FROM golang:1.23-alpine AS builder

# 部分网络无法直连 proxy.golang.org / sum.golang.org，默认改用 goproxy.cn；
# 可通过 --build-arg GOPROXY=... 覆盖。GOSUMDB=off 不放松 go.sum 的内容校验。
ARG GOPROXY=https://goproxy.cn,direct
ARG GOSUMDB=off
ENV GOPROXY=${GOPROXY} GOSUMDB=${GOSUMDB}

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate

FROM alpine:3.20

RUN apk add --no-cache ca-certificates tzdata \
 && adduser -D -u 10001 app \
 && mkdir -p /app/data

WORKDIR /app
COPY --from=builder /out/ /usr/local/bin/
COPY --from=builder /src/migrations /app/migrations
COPY --from=builder /src/configs /app/configs
RUN chown -R app:app /app

USER app
EXPOSE 8080

ENTRYPOINT ["api"]
