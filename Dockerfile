# syntax=docker/dockerfile:1
FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/quickmedia ./cmd/quickmedia

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/quickmedia /usr/local/bin/quickmedia
EXPOSE 8080/tcp 8554/tcp 1935/tcp 8000/udp 8001/udp 9000/udp
ENTRYPOINT ["/usr/local/bin/quickmedia"]
