#!/bin/sh
# Builds a release of HEAD, the same bytes on every machine:
#
#	release/build.sh [OUT]
#
# OUT, out/release unless told, then holds runwhp/, the folder a release
# installs, runwhp-windows-amd64.zip, which is made of it, and install.ps1. Run
# it from Git Bash, or on Linux. With RELEASE_TAG set, it must be v and the
# version cmd/runwhp gives itself, or that with -rc.N.
set -eu
cd "$(dirname "$0")/.."
out=${1:-out/release}

version=$(tr -d '\r' < cmd/runwhp/dockerapi_windows.go | sed -n 's/^var runwhpVersion = "\([0-9][0-9.]*\)"$/\1/p')
[ -n "$version" ] || { echo "no version in cmd/runwhp/dockerapi_windows.go" >&2; exit 1; }
case ${RELEASE_TAG:-v$version} in
"v$version" | "v$version"-rc.[0-9]*) ;;
*) echo "the tag is $RELEASE_TAG, and runwhp's version $version" >&2; exit 1 ;;
esac
if [ -n "$(git status --porcelain)" ]; then
	echo "there are changes that are not committed: a release is of a commit" >&2
	[ "${ALLOW_DIRTY:-}" = 1 ] || exit 1
fi

# Whatever this machine's settings are.
unset GOFLAGS GOEXPERIMENT GOAMD64 || true
export CGO_ENABLED=0 GOARCH=amd64 GOTOOLCHAIN="go$(sed -n 's/^go \([0-9.]*\).*/\1/p' go.mod)"
host=$(go env GOHOSTOS)

rm -rf "$out/runwhp" "$out"/runwhp-windows-amd64.zip "$out/install.ps1" "$out/SHA256SUMS"
mkdir -p "$out/runwhp"
dir=$(cd "$out/runwhp" && pwd)

# What Windows shows of a program: its name, version and that it wants no
# administrator. .gitignore has these files, so that the build stays the
# commit's.
res=github.com/tc-hib/go-winres@v0.3.3
trap 'rm -f cmd/runwhp/rsrc_windows_amd64.syso cmd/containerd-shim-runwhp-v1/rsrc_windows_amd64.syso' EXIT
resource() { # PACKAGE FILE DESCRIPTION
	GOOS=$host go run $res simply --arch amd64 --out "cmd/$1/rsrc" --manifest cli \
		--product-name runwhp --product-version "$version" --file-version "$version" \
		--original-filename "$2" --file-description "$3" --copyright "The runwhp authors, MIT License"
}
resource runwhp runwhp.exe "runwhp, containers without administrator rights"
resource containerd-shim-runwhp-v1 containerd-shim-runwhp-v1.exe "runwhp's shim for containerd"

# Go would record the commit too, but with a version made of whatever tags
# this clone has.
commit=$(git rev-parse HEAD)
when=$(TZ=UTC0 git log -1 --date=format-local:%Y-%m-%dT%H:%M:%SZ --format=%cd)
stamp="-s -w -buildid= -X main.releaseCommit=$commit -X main.releaseTime=$when"

pids=
build() { # GOOS FILE PACKAGE [FLAGS...]
	goos=$1 file=$2 pkg=$3
	shift 3
	GOOS=$goos go build -trimpath -buildvcs=false -ldflags="$stamp" "$@" -o "$dir/$file" "$pkg" &
	pids="$pids $!"
}
build windows runwhp.exe ./cmd/runwhp
build windows runwhp-compose.exe ./cmd/runwhp -tags compose
build windows containerd-shim-runwhp-v1.exe ./cmd/containerd-shim-runwhp-v1
build linux runwhp-init ./guest/init
build freebsd runwhp-init-freebsd ./guest/init-freebsd
(cd guest/buildkitd && GOOS=linux go build -trimpath -buildvcs=false -ldflags='-s -w -buildid=' -o "$dir/runwhp-buildkitd" .) &
pids="$pids $!"
for p in $pids; do wait "$p"; done

text() { tr -d '\r' < "$1" | sed 's/$/\r/' > "$2"; }
text LICENSE "$dir/LICENSE.txt"
text release/uninstall.ps1 "$dir/uninstall.ps1"
text release/install.ps1 "$out/install.ps1"
GOOS=$host go run ./release/pack -dir "$dir" -zip "$out/runwhp-windows-amd64.zip" -time "$when"
echo "runwhp $version, of $(git rev-parse --short HEAD), is in $out"
