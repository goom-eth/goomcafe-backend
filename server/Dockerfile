# syntax=docker/dockerfile:1

# The Goom Cafe core as one small image: a single static program, no shell,
# not running as root. The database's migrations are inside the program.
#
# Build from the server/ folder:
#
#   docker build -t goomcafe-server --build-arg VERSION=0.1.0 .
#
# It needs GOOMCAFE_DATABASE_URL, GOOMCAFE_AUTH_KEY, GOOMCAFE_PUBLIC_URL and
# GOOMCAFE_TRUSTED_PROXY to serve. Bring the database to the program's version
# first, with the same image:
#
#   docker run --rm -e GOOMCAFE_DATABASE_URL=… goomcafe-server migrate up

FROM golang:1.26-alpine AS build
WORKDIR /src

# Dependencies first, so that they are cached between builds.
COPY go.mod go.sum* ./
RUN go mod download

COPY . .

ARG VERSION=dev
ARG COMMIT=
ARG DATE=
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w \
        -X goomcafe.et/server/internal/platform/buildinfo.Version=${VERSION} \
        -X goomcafe.et/server/internal/platform/buildinfo.Commit=${COMMIT} \
        -X goomcafe.et/server/internal/platform/buildinfo.Date=${DATE}" \
      -o /out/goomcafe ./cmd/goomcafe
# The data folder, empty. A volume mounted on it starts with its owner, so
# the server, which does not run as root, can write the photos there.
RUN mkdir /out/data

# Distroless "static": certificates and time zones, nothing else.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/goomcafe /goomcafe
COPY --from=build --chown=nonroot:nonroot /out/data /data

ENV GOOMCAFE_ENV=prod \
    GOOMCAFE_HTTP_ADDR=:8080
EXPOSE 8080
USER nonroot:nonroot

# The image has no curl, so the program checks itself.
HEALTHCHECK --interval=10s --timeout=4s --start-period=5s --retries=3 \
  CMD ["/goomcafe", "healthcheck"]

ENTRYPOINT ["/goomcafe"]
CMD ["serve"]
