#!/bin/bash
# catalog-entry.sh COMMIT DIGEST: the entry for a published version in internal/catalog/extensions.json of
# Servera. It names the file at the commit of the tag, the hash of its bytes, and the image by digest.
set -euo pipefail
cd "$(dirname "$0")/.."
file=extension.compose.yaml
of() { git show "$1:$file" | sed -n "s/^ *$2: //p" | head -1; }
jq -n --arg id temporary-build-servers --arg name "$(of "$1" name)" --arg about "$(of "$1" about)" --arg version "$(of "$1" version)" \
  --arg source "https://github.com/servera-build/extension-temporary-build-servers/blob/$1/$file" \
  --arg sha256 "$(git show "$1:$file" | openssl dgst -sha256 -r | cut -d' ' -f1)" \
  --arg image "$(of "$1" image)@$2" '$ARGS.named'
