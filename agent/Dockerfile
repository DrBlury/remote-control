FROM golang:1.23 AS builder
WORKDIR /src

COPY go.work go.mod ./
COPY gen ./gen
COPY agent ./agent

WORKDIR /src/agent
RUN go mod download
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /out/agent ./cmd/agent

FROM gcr.io/distroless/base-debian12
COPY --from=builder /out/agent /usr/local/bin/agent
WORKDIR /app
ENTRYPOINT ["/usr/local/bin/agent"]
