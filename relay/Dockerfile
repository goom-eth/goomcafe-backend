# syntax=docker/dockerfile:1

# The buzz relay as one small image. Build from the relay/ folder:
#
#   docker build -t goomcafe-relay .
#   docker run --rm -p 127.0.0.1:8091:8091 goomcafe-relay

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/relay ./cmd/relay

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/relay /relay
ENV RELAY_ADDR=:8091
EXPOSE 8091
USER nonroot:nonroot
HEALTHCHECK --interval=10s --timeout=4s --start-period=3s --retries=3 \
  CMD ["/relay", "healthcheck"]
ENTRYPOINT ["/relay"]
CMD ["serve"]
