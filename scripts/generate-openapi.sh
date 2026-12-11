#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

if [[ "$(swag --version)" != "swag version v1.8.4" ]]; then
  echo 'Install the pinned generator: go install github.com/swaggo/swag/cmd/swag@v1.8.4' >&2
  exit 1
fi
framework_dir=$(GOWORK=off go list -m -f '{{.Dir}}' github.com/FlyTOmeLight/server-go)
temporary_output=$(mktemp -d)
trap 'rm -rf "$temporary_output"' EXIT

swag init -d "internal/app/prompt,sdk/go/promptv1,$framework_dir/errors,$framework_dir/apierr,pkg/promptspec" \
  -g controller.go --parseInternal --outputTypes json,yaml -o "$temporary_output"

for artifact in swagger.json swagger.yaml; do
  if [[ "${1:-}" == "--check" ]]; then
    cmp "$temporary_output/$artifact" "doc/openapi/$artifact"
  else
    cp "$temporary_output/$artifact" "doc/openapi/$artifact"
  fi
done
