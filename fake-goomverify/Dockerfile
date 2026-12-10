# syntax=docker/dockerfile:1

# The fake Goom Verify partner API as one small image. Build from the
# fake-goomverify/ folder:
#
#   docker build -t fake-goomverify .
#   docker run --rm -p 127.0.0.1:8090:8090 fake-goomverify

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/fake-goomverify ./cmd/fake-goomverify

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/fake-goomverify /fake-goomverify
ENV FAKEGV_ADDR=:8090
EXPOSE 8090
USER nonroot:nonroot
HEALTHCHECK --interval=10s --timeout=4s --start-period=3s --retries=3 \
  CMD ["/fake-goomverify", "healthcheck"]
ENTRYPOINT ["/fake-goomverify"]
CMD ["serve"]
