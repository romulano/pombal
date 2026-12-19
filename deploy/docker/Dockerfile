# syntax=docker/dockerfile:1.7

FROM golang:1.27-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-buildvcs=false
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/pombal-api ./cmd/pombal-api

FROM gcr.io/distroless/static:nonroot AS api
COPY --from=build /out/pombal-api /pombal-api
USER nonroot:nonroot
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=3 CMD ["/pombal-api", "healthcheck"]
ENTRYPOINT ["/pombal-api"]
