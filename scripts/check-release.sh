#!/usr/bin/env bash

# Check the public Go module from a full checkout, including its release tags.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
cd "$root"
# A release describes this module independently of a surrounding Go workspace.
export GOWORK=off

mode=${1:-report}
version=${2:-}
case "$mode:$#" in
report:0 | proposed:2 | published:2) ;;
*)
	echo "usage: scripts/check-release.sh [proposed VERSION | published VERSION]" >&2
	exit 2
	;;
esac
if [[ "$mode" != report && "$version" != v[0-9]* ]]; then
	echo "release check: expected a Go version tag, got '$version'" >&2
	exit 2
fi

# Read freshly pushed versions of this module from Git. Third-party modules
# keep using the configured Go proxy and its immutable version downloads.
module=$(go list -m)
configured=$(go env GONOPROXY)
export GONOPROXY="${configured:+$configured,}$module"
pin=$(jq -er '.tools.goreleaseVersion' schema/provenance.json)
gorelease() {
	GOTOOLCHAIN=auto go run "golang.org/x/exp/cmd/gorelease@$pin" "$@"
}

# Publication checks the tag's module path. Compatibility with a preceding
# release is checked while the proposed tag can still be changed.
if [[ "$mode" == published ]]; then
	gorelease -base=none -version="$version"
	exit 0
fi
previous=$(git for-each-ref --sort=-v:refname --count=1 --format='%(refname:strip=2)' 'refs/tags/v*')
base=${previous:-none}
echo "checking $module against $base"
if [[ "$mode" == proposed ]]; then
	if [[ "$version" != v0.* ]]; then
		gorelease -base="$base" -version="$version"
		exit 0
	fi
	# A v0 proposal checks its module version and reports all public API drift.
	gorelease -base=none -version="$version"
fi
if [[ "$base" != none ]]; then
	gorelease -base="$base"
fi
