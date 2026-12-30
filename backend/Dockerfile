# Builder stage
FROM golang:1.24-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG GIT_SHA=unknown
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags "-X github.com/hash-walker/giki-wallet/internal/monitoring.Revision=$GIT_SHA" -o /app/server ./cmd/main.go

FROM alpine:latest

RUN apk add --no-cache curl tzdata

WORKDIR /app

COPY --from=builder /app/server .

EXPOSE 8080

CMD ["./server"]





