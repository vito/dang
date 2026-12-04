#!/bin/sh
# Runs app.dang three ways and compares what they print: interpreted (reads
# block), compiled to JS replaying the whole program, and compiled to JS as a
# live app whose host replays each dispatch. Needs dang and node on PATH.
set -eu
cd "$(dirname "$0")"
out=${TMPDIR:-/tmp}/suspend-replay
rm -rf "$out"
mkdir -p "$out/host"

dang app.dang >"$out/interp.txt"

dang build --target js -o "$out/program.js" app.dang
node driver.js program "$out/program.js" >"$out/program.txt"

# The app alone, as a host loads it: without the script's driving statements.
sed '/^# --- drive$/,$d' app.dang >"$out/host/app.dang"
cp wait.mjs "$out/host/"
dang build --target js -o "$out/host.js" "$out/host/app.dang"
node driver.js host "$out/host.js" >"$out/host.txt"

cmp "$out/interp.txt" "$out/program.txt" && echo "program replay: same output as the interpreter"
cmp "$out/interp.txt" "$out/host.txt" && echo "dispatch replay: same output as the interpreter"
echo "--- the views and commands"
cat "$out/interp.txt"
echo "--- async or generator functions in the compiled app (after the runtime)"
sed -n '/^\/\/ ---- compiled Dang ----$/,$p' "$out/host.js" | grep -cE 'async |function\*|yield|await ' || true
