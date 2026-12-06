#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"

# Cloudflare Pages refuses to deploy any file over 25 MiB.
max_file_size=$((25 * 1024 * 1024))

# Build the WebAssembly playground module (cmd/dang-playground lives in the
# root module) and stage Go's wasm support shim alongside it. Both are
# build artifacts, ignored by git.
#
# The raw module is over Cloudflare's 25 MiB limit, so it ships gzipped
# (about a fifth of the size) and playground.js decompresses it with
# DecompressionStream. -s -w drops the wasm name section (function names in
# browser devtools; Go's own panic traces don't need it); -trimpath keeps
# build paths out of it.
( cd .. && GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o docs/js/dang.wasm ./cmd/dang-playground )
gzip -9 -n -f js/dang.wasm # replaces it with js/dang.wasm.gz
wasm_exec="$(go env GOROOT)/lib/wasm/wasm_exec.js"
if [ ! -f "$wasm_exec" ]; then
  wasm_exec="$(go env GOROOT)/misc/wasm/wasm_exec.js" # older Go layout
fi
cp "$wasm_exec" js/wasm_exec.js

# Fetch the editor's highlight query, the web-tree-sitter runtime, and the
# grammar wasms (from R2 — the build image can't run the tree-sitter CLI to
# build them, so publishGrammars uploads them to R2 and we fetch them here).
# Pure curl; best-effort: the editor just renders uncolored text if this fails.
chmod +x build-highlight-assets.sh
./build-highlight-assets.sh --runtime-only || echo "warning: highlight assets unavailable; playground editor will not be colored" >&2

# Generate the per-scheme CSS from the tinted-theming/schemes submodule
# (pinned at docs/schemes). The submodule is initialized here rather than
# assumed so that checkouts made without --recurse-submodules (and CI clones
# that skip submodules) still build.
if [ ! -d schemes/base16 ]; then
  git -C .. submodule update --init docs/schemes
fi
go run ./cmd/genthemes

# Regenerate the theme switcher's <option> list from the generated base16
# schemes. Committed (it only changes when schemes are added) so the booklit
# templates also work without this script.
{
  for scheme in css/base16/*.css; do
    name="$(basename "$scheme" .css)"
    name="${name#base16-}"
    echo "<option value=\"${name}\">${name}</option>"
  done
} > html/base16-options.tmpl

# Code blocks are highlighted at build time: Dang by tree-sitter (the grammar
# and highlight query the editors and the playground use, run as WebAssembly
# like the REPL's), shell/TOML/Go/Ruby/YAML by chroma. Neither needs cgo.
go run . -i lit/index.md -o . --html-templates html --save-search-index "$@"

# Fail here, in the docs check, rather than at deploy time.
too_big="$(find . -type f -size +"${max_file_size}"c)"
if [ -n "$too_big" ]; then
  echo "error: Cloudflare Pages rejects files over 25 MiB:" >&2
  echo "$too_big" >&2
  exit 1
fi
