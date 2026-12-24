#!/bin/sh
# Takes FreeBSD's kernel, its modules fusefs and nullfs, and its rescue
# program from the release that the file release names, unchanged, and leaves
# them in DIR with its copyright notice and its source, for
# kernel/push -freebsd to publish. Give DIR to runwhp as RUNWHP_FREEBSD to
# boot them before they are published.
#
#	freebsd/fetch.sh DIR [SETS]
#
# SETS is a directory with kernel.txz, base.txz and src.txz, or where to keep
# them (default: DIR/sets).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
. "$here/release"
[ $# -ge 1 ] || { echo "usage: $0 DIR [SETS]" >&2; exit 2; }
mkdir -p "$1"
dir=$(cd "$1" && pwd)
sets=${2:-$dir/sets}
mkdir -p "$sets"
url=https://download.freebsd.org/releases/amd64/$RELEASE-RELEASE

fetch() { # SET SHA256
	[ -f "$sets/$1.txz" ] || curl -fsSL --retry 5 -o "$sets/$1.txz" "$url/$1.txz"
	echo "$2  $sets/$1.txz" | sha256sum -c - >&2
}
fetch kernel "$KERNEL_SHA256" & k=$!
fetch base "$BASE_SHA256" & b=$!
fetch src "$SRC_SHA256" & s=$!
wait $k && wait $b && wait $s

# /rescue's programs are one file by many names, the first of which, in the
# set's order, is "[".
for f in kernel fusefs.ko nullfs.ko; do
	xz -dc "$sets/kernel.txz" | tar -xOf - "./boot/kernel/$f" > "$dir/$f" &
done
wait
xz -dc "$sets/base.txz" | tar -xOf - './rescue/[' > "$dir/rescue"
xz -dc "$sets/base.txz" | tar -xOf - ./COPYRIGHT > "$dir/COPYRIGHT"
cp "$sets/src.txz" "$dir/src.txz"
for f in kernel fusefs.ko nullfs.ko rescue COPYRIGHT; do
	[ -s "$dir/$f" ] || { echo "$f is not in the release's sets" >&2; exit 1; }
done
cat > "$dir/build-info.json" <<INFO
{
  "release": "$RELEASE",
  "revision": "$REVISION",
  "created": "$CREATED",
  "source": "$url",
  "kernelSet": "$KERNEL_SHA256",
  "baseSet": "$BASE_SHA256",
  "sourceSet": "$SRC_SHA256"
}
INFO
echo "FreeBSD $RELEASE-$REVISION in $dir" >&2
