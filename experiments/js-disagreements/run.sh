#!/bin/sh
# Programs that compile to JS without complaint and print something else
# than the interpreter does: runs each both ways and shows how the outputs
# differ. Needs dang and node on PATH.
#
#   nonlocal_return.dang        a block's `return` exits the innermost
#                               activation of its function, not the one it
#                               was written in ($Return carries a static id)
#   nonlocal_break.dang         the same for `break` ($catchBreak's id)
#   negative_int_division.dang  -7 / 2 is -3.5: unary minus leaves its node
#                               untyped, so arith takes the Float path, and
#                               skips the 53-bit overflow check too
#   erased_floats.dang          Floats shown through a type variable, a Map
#                               or a nested list print as Ints; a Numeric
#                               generic divides Ints as Floats
cd "$(dirname "$0")"
out=${TMPDIR:-/tmp}/js-disagreements
mkdir -p "$out"
for f in *.dang; do
  echo "=== $f"
  dang "$f" >"$out/$f.interp" 2>&1
  dang build --target js -o "$out/$f.js" "$f" && node "$out/$f.js" >"$out/$f.node" 2>&1
  if cmp -s "$out/$f.interp" "$out/$f.node"; then
    echo "agree"
  else
    # - the interpreter's lines, + the compiled program's
    diff -u "$out/$f.interp" "$out/$f.node" | tail -n +3
  fi
done
