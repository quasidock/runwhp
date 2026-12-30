#!/bin/sh
# Fuzzes what a guest can send the host, each target for a while, several
# at once. Run it from Git Bash, or on Linux, where the targets that need
# Windows are left out:
#
#	test/fuzz.sh [DURATION [TARGET...]]
#
# DURATION is go test's -fuzztime (default 60s), and TARGET a fuzz test's
# name (default: all of them).
#
# FUZZ_JOBS   how many targets run at once (default 4)
# FUZZ_PROCS  how many processes each has (default: the processors, shared)
# GO          the go command (default go)
#
# An input that fails is kept in the package's testdata/fuzz, where go test
# runs it from then on: commit it with the fix. Exits 1 if one did.
set -u
cd "$(dirname "$0")/.."
GO=${GO:-go}
time=${1:-60s}
[ $# -gt 0 ] && shift
jobs=${FUZZ_JOBS:-4}
procs=${FUZZ_PROCS:-$(($(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4) / jobs))}
[ "$procs" -ge 1 ] || procs=1
logs=$(mktemp -d)
trap 'rm -rf "$logs"' EXIT

# Each target, with its package: the files' names say what needs Windows.
targets=$(
	grep -rl --include='*_test.go' '^func Fuzz' internal | while read -r f; do
		case $f in
		*_windows_test.go) [ "$("$GO" env GOOS)" = windows ] || continue ;;
		esac
		sed -n 's/^func \(Fuzz[A-Za-z0-9]*\)(.*/\1/p' "$f" | while read -r t; do
			case " $* " in
			"  " | *" $t "*) echo "$t:./$(dirname "$f")" ;;
			esac
		done
	done | sort
)
[ -n "$targets" ] || { echo "no fuzz target $*" >&2; exit 2; }

n=0
for x in $targets; do
	t=${x%%:*}
	(
		"$GO" test -run '^$' -fuzz "^$t\$" -fuzztime "$time" -parallel "$procs" "${x#*:}" >"$logs/$t" 2>&1
		code=$?
		if [ $code = 0 ]; then
			echo "ok   $t: $(grep '^fuzz: elapsed' "$logs/$t" | tail -1 | sed 's/^fuzz: //')"
		else
			echo "FAIL $t"
			grep -v '^fuzz: elapsed' "$logs/$t" | head -60
			# Go ends the process of an input that runs for 10 s, and
			# says no more of it than this.
			grep -q 'hung or terminated unexpectedly: exit status 2' "$logs/$t" &&
				echo "     $t: that input most likely ran for over 10 s: time it with go test -run"
			touch "$logs/failed"
		fi
	) &
	n=$((n + 1))
	[ $((n % jobs)) = 0 ] && wait
done
wait
[ ! -e "$logs/failed" ]
