# syntax=docker/dockerfile:1
# One Dockerfile builds every Go binary in the repo. Pick one with
#   docker build --build-arg CMD=./demo/payment .

# Build stage: compile a static Go binary.
FROM golang:1.26.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY demo ./demo
ARG CMD=./cmd/api
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=${VERSION}" -o /out/app ${CMD}

# Runtime stage: only the binary, running as a non-root user.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]
