#!/bin/sh
# Version number and release notes, computed by cocogitto (cog) from the commit messages.
#
#   packaging/release.sh next          next version, e.g. v0.2.0
#   packaging/release.sh next pre      next pre-release, e.g. v0.2.0-rc.1
#   packaging/release.sh next 1.0.0    check a version chosen by hand
#   packaging/release.sh notes v0.2.0  release notes of HEAD since the last stable version
#
# The repository is not changed.
set -eu
cd "$(dirname "$0")/.."

fail() {
	echo "$*" >&2
	exit 1
}

next() {
	case ${1:-} in
	"" | pre)
		# cog would propose a new version even if there is no commit since the last one.
		[ -z "$(git tag --points-at HEAD | grep -Ex 'v[0-9]+\.[0-9]+\.[0-9]+')" ] ||
			fail "This commit is already released"
		# Without anything to release, cog prints a sentence and succeeds.
		out=$(cog bump --auto ${1:+--pre} --dry-run --skip-untracked) || exit 1
		;;
	*) out=v${1#v} ;;
	esac
	n='(0|[1-9][0-9]*)'
	if [ "$(printf '%s\n' "$out" | wc -l)" -ne 1 ] ||
		! printf '%s\n' "$out" | grep -Eqx "v$n\.$n\.$n(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?"; then
		case ${1:-} in
		"" | pre) fail "Nothing to release: no feat, fix or breaking change since the last version ($out)" ;;
		*) fail "Invalid version, expected something like 1.0.0 or 1.0.0-rc.1" ;;
		esac
	fi
	[ -z "$(git tag --list "$out")" ] || fail "$out already exists"
	last=$(git tag --list | grep -Ex 'v[0-9]+\.[0-9]+\.[0-9]+' | sort -V | tail -1)
	base=${out%%-*}
	if [ -n "$last" ] && [ "$(printf '%s\n' "$last" "$base" | sort -V | tail -1)" = "$last" ]; then
		fail "$out is not after $last"
	fi
	echo "$out"
}

# Pre-releases are left out, so that the notes of a version include those of its candidates.
# This takes other tags than those of the repository, hence a temporary clone.
notes() {
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	git clone -q --bare . "$tmp/repo.git"
	git clone -q "$tmp/repo.git" "$tmp/work"
	cp cog.toml "$tmp/work/"
	cd "$tmp/work"
	git checkout -q --detach "$(git --git-dir="$tmp/repo.git" rev-parse HEAD)"
	git tag --list 'v*-*' | xargs -r git tag -d >/dev/null
	git -c tag.gpgSign=false tag "$1"
	cog changelog --at "$1"
}

case ${1:-} in
next) next "${2:-}" ;;
notes) notes "${2:?version expected}" ;;
*) fail "usage: packaging/release.sh next [pre|<version>] | notes <version>" ;;
esac
