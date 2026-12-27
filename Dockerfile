# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM node:24-alpine AS frontend-builder
WORKDIR /src/web

COPY web/package.json web/package-lock.json ./
RUN npm ci

COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS backend-builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY web/embed.go ./web/embed.go
COPY --from=frontend-builder /src/web/dist ./web/dist

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/gitlab-ci-analyzer ./cmd/server

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=backend-builder /out/gitlab-ci-analyzer /gitlab-ci-analyzer

EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/gitlab-ci-analyzer"]
