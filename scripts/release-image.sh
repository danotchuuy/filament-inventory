#!/bin/sh
# Build the server image and push it to Docker Hub under version tags.
#
# The version comes from the VERSION file (MAJOR.MINOR.PATCH). Three tags are
# pushed: the exact version, MAJOR.MINOR, and latest. An exact version that is
# already on Docker Hub is never overwritten: bump VERSION first.
set -eu

IMAGE="${IMAGE:-danotchuuy/filament-inventory}"
cd "$(dirname "$0")/.."

VERSION="$(tr -d ' \n' < VERSION)"
case "$VERSION" in
  [0-9]*.[0-9]*.[0-9]*) ;;
  *) echo "VERSION must look like 1.2.3, got '$VERSION'" >&2; exit 1 ;;
esac
MINOR="${VERSION%.*}"
REVISION="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
if [ -n "$(git status --porcelain 2>/dev/null)" ]; then
  echo "The working tree has uncommitted changes; commit them so the image matches a commit." >&2
  exit 1
fi
if docker manifest inspect "$IMAGE:$VERSION" >/dev/null 2>&1; then
  echo "$IMAGE:$VERSION is already published. Bump VERSION to release a change." >&2
  exit 1
fi

docker build \
  --build-arg VERSION="$VERSION" --build-arg REVISION="$REVISION" \
  -t "$IMAGE:$VERSION" -t "$IMAGE:$MINOR" -t "$IMAGE:latest" .
for tag in "$VERSION" "$MINOR" latest; do
  docker push "$IMAGE:$tag"
done
echo "Published $IMAGE:$VERSION (also :$MINOR and :latest) from $REVISION"
