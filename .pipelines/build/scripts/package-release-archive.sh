#!/bin/bash
set -euo pipefail

: "${SOURCE_DIR:?}" "${PACKAGE_DIR:?}" "${OUT_DIR:?}" "${COMPONENT:?}" "${ARCH:?}" "${VERSION:?}"
if [[ ! "$ARCH" =~ ^(amd64|arm64)$ || ! "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([.-][a-zA-Z0-9.-]+)?$ ]]; then
    echo "Invalid archive architecture or version: $ARCH $VERSION" >&2
    exit 1
fi

STAGING=$(mktemp -d)
trap 'rm -rf "$STAGING"' EXIT
cp "$SOURCE_DIR/release-sources.json" "$STAGING/"
case "$COMPONENT" in
    cni)
        NAME=azure-cilium-ipam
        mkdir -p "$STAGING/bin" "$STAGING/examples/cilium-operator-ipam" \
            "$STAGING/cni/scripts" "$STAGING/docs"
        for binary in azure-vnet azure-cilium-ipam; do
            test -s "$PACKAGE_DIR/bin/$binary"
            cp "$PACKAGE_DIR/bin/$binary" "$STAGING/bin/"
        done
        bash "$SOURCE_DIR/cni/scripts/gen-transparent-tunnel-conflist.sh" \
            "$SOURCE_DIR/cni/azure-linux.conflist" "$STAGING/azure-transparent-tunnel.conflist"
        cp "$SOURCE_DIR/cni/azure-linux.conflist" "$STAGING/cni/"
        cp "$SOURCE_DIR/cni/scripts/gen-transparent-tunnel-conflist.sh" "$STAGING/cni/scripts/"
        cp -R "$SOURCE_DIR/examples/cilium-operator-ipam/." "$STAGING/examples/cilium-operator-ipam/"
        cp "$SOURCE_DIR/docs/cilium-operator-ipam.md" "$STAGING/docs/"
        ;;
    pod-nsg-controller)
        NAME=pod-nsg-controller
        mkdir -p "$STAGING/bin"
        test -s "$PACKAGE_DIR/bin/pod-nsg-controller"
        cp "$PACKAGE_DIR/bin/pod-nsg-controller" "$STAGING/bin/"
        cp -R "$SOURCE_DIR/pod-nsg-controller/config" "$STAGING/"
        cp "$SOURCE_DIR/pod-nsg-controller/README.md" "$STAGING/"
        if ! grep -q 'image: pod-nsg-controller:latest' "$STAGING/config/manager/manager.yaml"; then
            echo "Controller deployment image placeholder changed; cannot pin the release" >&2
            exit 1
        fi
        sed -i "s|image: pod-nsg-controller:latest|image: mcr.microsoft.com/containernetworking/pod-nsg-controller:${VERSION}-0|" \
            "$STAGING/config/manager/manager.yaml"
        if ! grep -q 'imagePullPolicy: Never' "$STAGING/config/manager/manager.yaml"; then
            echo "Controller deployment pull policy changed; cannot prepare the release" >&2
            exit 1
        fi
        sed -i 's/imagePullPolicy: Never/imagePullPolicy: IfNotPresent/' "$STAGING/config/manager/manager.yaml"
        ;;
    *)
        echo "Unknown release component: $COMPONENT" >&2
        exit 1
        ;;
esac
chmod 0755 "$STAGING"/bin/*
mkdir -p "$OUT_DIR"
ARCHIVE="$NAME-linux-$ARCH-$VERSION.tgz"
tar -czf "$OUT_DIR/$ARCHIVE" -C "$STAGING" .
(cd "$OUT_DIR" && sha256sum "$ARCHIVE" >"$ARCHIVE.sha256")
