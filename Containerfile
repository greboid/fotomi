FROM golang:1.27.5-alpine3.25 AS builder

ENV CGO_ENABLED=0

WORKDIR /src
COPY . .

# purego binaries otherwise request the glibc loader; musl's loader also satisfies libc/libdl/libpthread.
RUN mkdir -p /rootfs/data /rootfs/usr/libexec/secret-env && \
    chown -R 65532:65532 /rootfs/data && \
    go build -trimpath -ldflags "-s -w -I /lib/ld-musl-$(uname -m).so.1" -o /rootfs/usr/libexec/secret-env/fotomi .

FROM alpine:3.25.1 AS secret-env

ARG SECRET_ENV_TAG="v0.2.0"

RUN apk add --no-cache git=2.56.1-r0 rust=1.100.1-r0 cargo=1.100.1-r0 musl-dev=1.2.6-r7
RUN git clone --depth=1 -b $SECRET_ENV_TAG https://git.mouse-lake.ts.net/greboid/secret-env /src
WORKDIR /src
RUN RUSTFLAGS='-C target-feature=+crt-static' cargo build --release --locked

FROM alpine:3.25.1

RUN apk add --no-cache ffmpeg libraw onnxruntime tzdata vips vips-heif vips-jxl && \
    adduser -D -H -u 65532 nonroot

COPY --from=builder /rootfs /
COPY --from=secret-env /src/target/release/secret-env /fotomi
COPY secret-env.conf /etc/secret-env/fotomi.conf

USER 65532:65532
WORKDIR /data
ENV DATA_DIR=/data
VOLUME /data
EXPOSE 2283
ENTRYPOINT ["/fotomi"]
