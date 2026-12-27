#!/usr/bin/env bash
set -euo pipefail

# Images published either side of the rename all live under this path and stay
# pullable. Deploy pins a source SHA, so nothing here decides adoption.
registry="ghcr.io"
image_name="coilyco/mcp-beaver"

if [ -z "${GITHUB_TOKEN:-}" ]; then
  echo "GITHUB_TOKEN is required for the trusted image-publish lane." >&2
  exit 1
fi

sha="${GITHUB_SHA:-$(git rev-parse HEAD)}"
case "${sha}" in
  *[!0-9a-f]*|"")
    echo "mcp-beaver source sha is not a lowercase hexadecimal commit id." >&2
    exit 1
    ;;
esac
if [ "${#sha}" -ne 40 ]; then
  echo "mcp-beaver source sha must be a full 40-character commit id." >&2
  exit 1
fi

image="${registry}/${image_name}:${sha}"
docker_config="$(mktemp -d)"
trap 'rm -rf "${docker_config}"' EXIT
chmod 700 "${docker_config}"
export DOCKER_CONFIG="${docker_config}"

printf '%s' "${GITHUB_TOKEN}" \
  | docker login "${registry}" --username "${GITHUB_ACTOR:-coilyco-ops}" --password-stdin

impact="$(bash scripts/image-impact.sh "${registry}/${image_name}" "${sha}")"
if [ "${impact}" != "true" ]; then
  echo "==> no runtime input changed since the last published image, not publishing"
  echo "published=false" >>"${GITHUB_OUTPUT:-/dev/null}"
  exit 0
fi

# A tag names one image (COI-1828), so only an absent tag is built.
# A re-run still reports published=true, so a failed notify step can be retried.
if existing="$(docker manifest inspect "${image}" 2>&1)"; then
  digest="$(docker buildx imagetools inspect "${image}" --format '{{.Manifest.Digest}}')"
  echo "==> ${image} is already published at ${digest}, so nothing was built." >&2
  echo "A change needs a source commit, which gets a new tag." >&2
  echo "published=true" >>"${GITHUB_OUTPUT:-/dev/null}"
  exit 0
elif ! printf '%s' "${existing}" | grep -qiE 'no such manifest|manifest unknown'; then
  echo "could not tell whether ${image} exists: ${existing}" >&2
  exit 1
fi

echo "==> building ${image}"
docker build --pull \
  --build-arg VERSION="${sha}" \
  --label "org.opencontainers.image.source=https://github.com/coilyco/mcp-beaver" \
  -t "${image}" .

echo "==> publishing ${image}"
docker push "${image}"

docker manifest inspect "${image}" >/dev/null
echo "verified immutable manifest ${image}"
echo "published=true" >>"${GITHUB_OUTPUT:-/dev/null}"
