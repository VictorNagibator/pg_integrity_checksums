# Standalone CLI image. It contains no PostgreSQL server; point it at any
# reachable database with --dsn or DATABASE_URL.
FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/VictorNagibator/pg_integrity_checksums/cli/internal/cli.Version=$VERSION" \
    -o /out/pg_integrity_checksums ./cmd/pg_integrity_checksums

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
RUN apk add --no-cache ca-certificates
COPY --from=build /out/pg_integrity_checksums /usr/local/bin/pg_integrity_checksums
USER 65532:65532
ENTRYPOINT ["pg_integrity_checksums"]
