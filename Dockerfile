# syntax=docker/dockerfile:1
# Cross-compiles natively on the build host for each target (amd64 / arm64) — no QEMU emulation.
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/linkedin-bot ./cmd/linkedin-bot

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/linkedin-bot /app/linkedin-bot
COPY data /app/data
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/app/linkedin-bot"]
