# ---------- Builder ----------
FROM --platform=$BUILDPLATFORM golang:1.27 AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /app

ARG REPOSITORY
ARG VERSION=dev
ARG REVISION=none
ARG BUILDTIME

COPY go.mod go.sum ./
RUN go mod download

COPY ./pkg ./pkg
COPY ./apps/billing/gen ./apps/billing/gen
COPY ./apps/integrations/dodo ./apps/integrations/dodo
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
     -ldflags="-s -w \
         -X github.com/pitabwire/frame/v3/version.Repository=${REPOSITORY} \
         -X github.com/pitabwire/frame/v3/version.Version=${VERSION} \
         -X github.com/pitabwire/frame/v3/version.Commit=${REVISION} \
         -X github.com/pitabwire/frame/v3/version.Date=${BUILDTIME}" \
     -o /app/binary ./apps/integrations/dodo/cmd/

# ---------- Final ----------
FROM cgr.dev/chainguard/static:latest
LABEL maintainer="Bwire Peter <bwire517@gmail.com>"

USER 65532:65532

EXPOSE 80

ARG REPOSITORY
ARG VERSION
ARG REVISION
ARG BUILDTIME
LABEL org.opencontainers.image.title="Payments Dodo Payments Integration"
LABEL org.opencontainers.image.version=$VERSION
LABEL org.opencontainers.image.revision=$REVISION
LABEL org.opencontainers.image.created=$BUILDTIME
LABEL org.opencontainers.image.source=$REPOSITORY

WORKDIR /

COPY --from=builder /app/binary /integration

ENTRYPOINT ["/integration"]
