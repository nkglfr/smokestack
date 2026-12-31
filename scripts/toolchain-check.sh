#!/bin/sh
# The Go patch release is named in four places, and they have to agree.
#
# ci.yml and release.yml set GOTOOLCHAIN so that every build and every audit
# compiles with a named patch instead of whatever setup-go's manifest carries
# that day. AUDIT_TOOLCHAIN in the Makefile is the same version for the
# analysers, so the audit judges the binary that ships. The Dockerfile is the
# fourth: `docker build` inherits nothing from the job's environment, so
# without its own GOTOOLCHAIN the image is compiled with whatever the base
# image happens to hold.
#
# They drifted once already: 0.8.8 exists to carry a standard library fix,
# and its container image was built outside the mechanism that fix came
# through. A pin nobody remembers to move is worse than a floating tag,
# because it looks right. This makes forgetting one of the four fail here
# rather than ship.
set -eu

cd "$(dirname "$0")/.."

ci=$(sed -n 's/^  GOTOOLCHAIN: *//p' .github/workflows/ci.yml | head -1)
rel=$(sed -n 's/^  GOTOOLCHAIN: *//p' .github/workflows/release.yml | head -1)
mk=$(sed -n 's/^AUDIT_TOOLCHAIN *?*= *//p' Makefile | head -1)
img=$(sed -n 's/^ENV GOTOOLCHAIN=//p' Dockerfile | head -1)

bad=0
for pair in "ci.yml:$ci" "release.yml:$rel" "Makefile:$mk" "Dockerfile:$img"; do
	name=${pair%%:*}
	value=${pair#*:}
	if [ -z "$value" ]; then
		echo "$name names no Go toolchain" >&2
		bad=1
	fi
done
[ "$bad" -eq 0 ] || exit 1

if [ "$ci" != "$rel" ] || [ "$ci" != "$mk" ] || [ "$ci" != "$img" ]; then
	echo "the four Go toolchain pins disagree:" >&2
	echo "  .github/workflows/ci.yml       $ci" >&2
	echo "  .github/workflows/release.yml  $rel" >&2
	echo "  Makefile AUDIT_TOOLCHAIN       $mk" >&2
	echo "  Dockerfile GOTOOLCHAIN         $img" >&2
	exit 1
fi

echo "the four Go toolchain pins agree on $ci"
