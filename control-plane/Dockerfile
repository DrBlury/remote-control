FROM golang:1.23 AS builder
WORKDIR /src

COPY go.work go.mod ./
COPY gen ./gen
COPY control-plane ./control-plane

WORKDIR /src/control-plane
RUN go mod download
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /out/control-plane ./cmd/control-plane

FROM gcr.io/distroless/base-debian12
COPY --from=builder /out/control-plane /usr/local/bin/control-plane
WORKDIR /app
COPY control-plane/migrations ./migrations
EXPOSE 8443
ENTRYPOINT ["/usr/local/bin/control-plane"]
