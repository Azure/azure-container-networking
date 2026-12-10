ARG ARCH
# IMG=mcr.microsoft.com/oss/go/microsoft/golang:1.26.10-1
# echo "${IMG}@$(skopeo inspect docker://${IMG} --format '{{.Digest}}')"
FROM --platform=linux/${ARCH} mcr.microsoft.com/oss/go/microsoft/golang:1.26.12-1@sha256:e54d93f16133d1d4faafd0ab86d077de8b0493d90e3bf0162ae082e6fc688128 AS go
ARG VERSION
ARG DEBUG
ARG OS
ARG ARCH
WORKDIR /bpf-prog/ipv6-hp-bpf
COPY ./bpf-prog/ipv6-hp-bpf .
COPY ./bpf-prog/ipv6-hp-bpf/cmd/ipv6-hp-bpf/*.go /bpf-prog/ipv6-hp-bpf/
COPY ./bpf-prog/ipv6-hp-bpf/include/helper.h /bpf-prog/ipv6-hp-bpf/include/helper.h
RUN apt-get update && apt-get install -y llvm clang linux-libc-dev libbpf-dev libc6-dev nftables iproute2
RUN mkdir -p /tmp/lib
RUN if [ "$ARCH" = "arm64" ]; then \
    apt-get install -y gcc-aarch64-linux-gnu && \
    ARCH=aarch64-linux-gnu && \
    cp /lib/"$ARCH"/ld-linux-aarch64.so.1 /tmp/lib/ && \
    for dir in /usr/include/"$ARCH"/*; do ln -s "$dir" /usr/include/$(basename "$dir"); done; \
    elif [ "$ARCH" = "amd64" ]; then \
    apt-get install -y gcc-multilib && \
    ARCH=x86_64-linux-gnu && \
    cp /lib/"$ARCH"/ld-linux-x86-64.so.2 /tmp/lib/ && \
    for dir in /usr/include/"$ARCH"/*; do ln -s "$dir" /usr/include/$(basename "$dir"); done; \
    fi && \
    ln -sfn /usr/include/"$ARCH"/asm /usr/include/asm && \
    cp /lib/"$ARCH"/libnftables.so.1 /tmp/lib/ && \
    cp /lib/"$ARCH"/libedit.so.2 /tmp/lib/ && \
    cp /lib/"$ARCH"/libc.so.6 /tmp/lib/ && \
    cp /lib/"$ARCH"/libmnl.so.0 /tmp/lib/ && \
    cp /lib/"$ARCH"/libnftnl.so.11 /tmp/lib/ && \
    cp /lib/"$ARCH"/libxtables.so.12 /tmp/lib/ && \
    cp /lib/"$ARCH"/libjansson.so.4 /tmp/lib/ && \
    cp /lib/"$ARCH"/libgmp.so.10 /tmp/lib/ && \
    cp /lib/"$ARCH"/libtinfo.so.6 /tmp/lib/ && \
    cp /lib/"$ARCH"/libbsd.so.0 /tmp/lib/ && \
    cp /lib/"$ARCH"/libmd.so.0 /tmp/lib/
ENV C_INCLUDE_PATH=/usr/include/bpf
ENV GOEXPERIMENT=ms_nocgo_opensslcrypto
RUN if [ "$DEBUG" = "true" ]; then echo "\n#define DEBUG" >> /bpf-prog/ipv6-hp-bpf/include/helper.h; fi
RUN GOOS=$OS CGO_ENABLED=0 go generate ./...
RUN GOOS=$OS CGO_ENABLED=0 go build -a -o /go/bin/ipv6-hp-bpf -trimpath -ldflags "-s -w -X main.version="$VERSION"" -gcflags="-dwarflocationlists=true" .

# mcr.microsoft.com/azurelinux/distroless/base:3.0
FROM mcr.microsoft.com/azurelinux/distroless/base:3.0@sha256:785a3d183fc52f45827cd2fcccdb629362a3df9126f45db637942e59130fef7b AS linux
COPY --from=go /go/bin/ipv6-hp-bpf /ipv6-hp-bpf
COPY --from=go /usr/sbin/nft /usr/sbin/nft
COPY --from=go /sbin/ip /sbin/ip
COPY --from=go /tmp/lib/* /lib
CMD ["/ipv6-hp-bpf"]
