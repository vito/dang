#!/bin/sh
# Runs the round 6 probes (agree_test.go) from the repository's root: they
# use pkg/dang's test helpers, so the file is copied in for the run. Needs
# go and node on PATH.
set -eu
cd "$(dirname "$0")/../.."
cp experiments/round6/agree_test.go pkg/dang/zz_agree_test.go
trap 'rm -f pkg/dang/zz_agree_test.go' EXIT
go test ./pkg/dang -run TestRound6BackendsAgree -v 2>&1 |
  grep -v '^=== ' | sed 's/^    zz_agree_test.go:[0-9]*: //'
