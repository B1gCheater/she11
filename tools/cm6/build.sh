#!/usr/bin/env bash
# Rebuild the vendored CodeMirror 6 bundle used by the WebUI editor.
# The generated editor.js is committed, so building she11 never needs Node.
set -euo pipefail
cd "$(dirname "$0")"
if [ ! -d node_modules ]; then
  npm ci --no-audit --no-fund
fi
npm run build
echo "done: src/commander/webassets/vendor/cm6/editor.js"
