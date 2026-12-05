#!/usr/bin/env bash
# What the live check's reach graph costs programs with no `live`: compares
# two checkouts of the repository, before and after.
#
#   bench.sh <old checkout> <new checkout>
#
# Three measurements:
#   1. inference alone (reach_bench_test.go), of a generated script of 1500
#      types and 1500 functions, and of the std module HTML, a directory
#      module with no `live`: time and allocations;
#   2. the interpreter end to end on that script;
#   3. the interpreter over the test corpus: every test the JS conformance
#      table marks `pass` (no GraphQL server needed).
# Needs go, and benchstat if it is to summarize (go run fetches it).
set -eu
old=$(cd "$1" && pwd)
new=$(cd "$2" && pwd)
here=$(cd "$(dirname "$0")" && pwd)
work=${TMPDIR:-/tmp}/reach-bench
rm -rf "$work"
mkdir -p "$work/big"

# The generated script: types with methods, an interface called through,
# functions passing blocks to builtins and calling each other, and a few
# statements.
{
  echo 'interface Bumper {'
  echo '  bump(n: Int!): Int!'
  echo '}'
  echo
  echo 'let via(b: Bumper!, n: Int!): Int! { b.bump(n) }'
  i=0
  while [ $i -lt 1500 ]; do
    prev=$((i > 0 ? i - 1 : 0))
    echo
    echo "type T$i implements Bumper {"
    echo "  v: Int! = $i"
    echo
    echo "  bump(n: Int!): Int! { v + n }"
    echo
    echo "  twice: Int! { bump(v) + bump(1) }"
    echo "}"
    echo
    echo "let f$i(x: Int!): Int! {"
    echo "  let t = T$i()"
    echo "  let xs = [x, $i].map { y => y + t.twice }"
    echo "  let sum = xs.reduce(0) { a, b => a + b }"
    echo "  if (x > 1000000) { f$prev(x - 1) } else { sum + via(t, x) }"
    echo "}"
    i=$((i + 1))
  done
  echo
  echo 'print(f0(1) + f749(2) + f1499(3))'
} >"$work/big/big.dang"
wc -lc "$work/big/big.dang"

for side in old new; do
  eval "src=\$$side"
  cp "$here/reach_bench_test.go" "$src/pkg/dang/zz_reach_bench_test.go"
  (cd "$src" && go build -o "$work/dang-$side" ./cmd/dang)
  (cd "$src" && REACH_BENCH_FILE="$work/big/big.dang" REACH_BENCH_DIR="$src/pkg/dang/std/html" \
    go test ./pkg/dang -run '^$' -bench 'BenchmarkReachInfer(File|Dir)$' -benchtime "${BENCHTIME:-20x}" -count "${COUNT:-8}" >"$work/bench-$side.txt")
  rm "$src/pkg/dang/zz_reach_bench_test.go"
done
echo "--- 1. inference alone"
(cd "$new" && go run golang.org/x/perf/cmd/benchstat@latest "$work/bench-old.txt" "$work/bench-new.txt") ||
  grep -h Benchmark "$work/bench-old.txt" "$work/bench-new.txt"

# ms prints how long a command takes, in milliseconds.
ms() {
  local start=${EPOCHREALTIME/./}
  "$@" >/dev/null 2>&1 || true
  local end=${EPOCHREALTIME/./}
  echo $(((end - start) / 1000))
}

echo "--- 2. the interpreter on the generated script, ms per run (old new), 10 rounds"
for round in $(seq "${SCRIPT_ROUNDS:-10}"); do
  echo "$(ms "$work/dang-old" "$work/big/big.dang") $(ms "$work/dang-new" "$work/big/big.dang")"
done

echo "--- 3. the interpreter over the corpus, ms per pass (old new), 6 rounds"
tests=$(grep '^pass ' "$new/tests/js_conformance.txt" | cut -d' ' -f2)
echo "$(echo "$tests" | wc -l) scripts"
corpus() {
  for t in $tests; do "$1" "$t"; done
}
cd "$new/tests"
for round in $(seq "${CORPUS_ROUNDS:-6}"); do
  echo "$(ms corpus "$work/dang-old") $(ms corpus "$work/dang-new")"
done
