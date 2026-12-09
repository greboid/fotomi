FROM git.mouse-lake.ts.net/containers/golang:latest AS builder

ENV CGO_ENABLED=0

WORKDIR /src
COPY . .

# purego binaries otherwise request the glibc loader; musl's loader also satisfies libc/libdl/libpthread.
RUN mkdir -p /rootfs/data && \
    chown -R 65532:65532 /rootfs/data && \
    go build -trimpath -ldflags "-s -w -I /lib/ld-musl-$(uname -m).so.1" -o /rootfs/fotomi .

FROM alpine:3.24.4

RUN apk add --no-cache ffmpeg libraw onnxruntime tzdata vips vips-heif vips-jxl && \
    adduser -D -H -u 65532 nonroot

COPY --from=builder /rootfs /

USER 65532:65532
WORKDIR /data
ENV DATA_DIR=/data
VOLUME /data
EXPOSE 2283
ENTRYPOINT ["/fotomi"]
