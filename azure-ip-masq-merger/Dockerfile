ARG ARCH
ARG OS

# mcr.microsoft.com/oss/go/microsoft/golang:1.27-azurelinux3.0
FROM --platform=linux/${ARCH} mcr.microsoft.com/oss/go/microsoft/golang:1.27-azurelinux3.0@sha256:42dd2305459cb81b280e8948ee529446bc331023be00904f5c1f1c71d44f4f52 AS go

# mcr.microsoft.com/azurelinux/distroless/base:3.0
FROM --platform=linux/${ARCH} mcr.microsoft.com/azurelinux/distroless/base:3.0@sha256:785a3d183fc52f45827cd2fcccdb629362a3df9126f45db637942e59130fef7b AS mariner-distroless

FROM go AS azure-ip-masq-merger
ARG OS
ARG VERSION
WORKDIR /azure-ip-masq-merger
COPY ./azure-ip-masq-merger .
RUN GOOS=$OS CGO_ENABLED=0 go build -a -o /go/bin/ip-masq-merger -trimpath -ldflags "-s -w -X main.version="$VERSION"" -gcflags="-dwarflocationlists=true" .

FROM mariner-distroless AS linux
COPY --from=azure-ip-masq-merger /go/bin/ip-masq-merger /azure-ip-masq-merger
ENTRYPOINT [ "/azure-ip-masq-merger" ]
