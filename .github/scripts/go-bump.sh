#!/usr/bin/env bash
# Mechanical Go digest/patch bump (tiers 1-2) for the checkout in the current directory.
# Moves every golang image pin to the latest build of the branch's current Go minor and
# sets module toolchains to that patch. Never changes the minor, `go` floors, GOEXPERIMENT
# or go.sum; minor upgrades stay with the acn-go-version-bump skill.
# Prints the resolved patch version (x.y.z) on stdout; logs go to stderr.
set -euo pipefail

repo=mcr.microsoft.com/oss/go/microsoft/golang
os=azurelinux3.0

minor=$(grep -oP "^FROM.*golang:\K\d+\.\d+(?=-${os}@)" cni/Dockerfile | head -1)
[ -n "$minor" ] || { echo "cannot find the Go minor in cni/Dockerfile" >&2; exit 1; }

digest() { skopeo inspect --format '{{.Digest}}' "docker://$repo:$1"; }

patch=$(skopeo list-tags "docker://$repo" | jq -r '.Tags[]' |
  grep -P "^${minor//./\\.}\.\d+-${os}\$" | sed "s/-${os}\$//" | sort -V | tail -1)
[[ $patch =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "no ${minor}.x patch tag found" >&2; exit 1; }
floating=$(digest "${minor}-${os}")
echo "Go ${minor}: latest patch ${patch}, ${minor}-${os} digest ${floating}" >&2

mapfile -t files < <(git ls-files '*Dockerfile*' .pipelines/build/scripts/install-go.sh)
export MINOR=$minor PATCH=$patch OS=$os FLOATING=$floating
# Floating minor tag pins (component Dockerfiles, install-go.sh).
perl -pi -e 's/golang:\Q$ENV{MINOR}-$ENV{OS}\E\@sha256:[0-9a-f]{64}/golang:$ENV{MINOR}-$ENV{OS}\@$ENV{FLOATING}/g' "${files[@]}"
# Patch tags (npm, bpf-prog). A build-revision suffix (x.y.z-N) is dropped because the plain
# x.y.z tag tracks the latest revision; the lookahead keeps x.y.z from matching longer versions.
perl -pi -e 's/golang:\Q$ENV{MINOR}\E\.\d+(?:-\d+)?(?![\d.])/golang:$ENV{PATCH}/g' "${files[@]}"

# Re-resolve digests pinned on patch tags (bpf-prog uses the plain Debian image).
mapfile -t tags < <(grep -ohP "golang:\K${patch//./\\.}[^@\s]*(?=@sha256:)" "${files[@]}" | sort -u)
for tag in "${tags[@]}"; do
  tag_digest=$(digest "$tag")
  [[ $tag_digest =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "cannot resolve digest for $repo:$tag" >&2; exit 1; }
  TAG=$tag DIGEST=$tag_digest perl -pi -e 's/golang:\Q$ENV{TAG}\E\@sha256:[0-9a-f]{64}/golang:$ENV{TAG}\@$ENV{DIGEST}/g' "${files[@]}"
done

mapfile -t mods < <(git ls-files '*go.mod' | grep -v '/vendor/')
perl -pi -e 's/^toolchain go\S+$/toolchain go$ENV{PATCH}/' "${mods[@]}"

echo "$patch"
