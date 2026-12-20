#!/bin/sh
# Print whether this revision needs a new image: usage image-impact.sh <image> <sha>.
#
# Every published image moves all of deploy's beaver releases, so a docs or CI
# commit must not publish one. The diff runs from the newest ancestor that has
# an image, so a revision following a failed publish still publishes.
set -eu

image="$1"
head="$2"
probe="${IMAGE_PROBE:-docker manifest inspect}"

if [ "${IMAGE_EVENT:-push}" = "workflow_dispatch" ]; then
  echo true
  exit 0
fi

for sha in $(git rev-list --first-parent --skip=1 --max-count=40 "$head"); do
  # shellcheck disable=SC2086
  if ! $probe "${image}:${sha}" >/dev/null 2>&1; then
    continue
  fi
  # What the Dockerfile compiles, and what builds it.
  if git diff --quiet "$sha" "$head" -- \
    cmd \
    internal \
    go.mod \
    go.sum \
    Dockerfile \
    scripts/publish-image.sh \
    scripts/image-impact.sh
  then
    echo false
  else
    echo true
  fi
  exit 0
done

echo "image-impact: no published ancestor found, publishing" >&2
echo true
