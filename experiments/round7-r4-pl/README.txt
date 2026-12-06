Round 7 probes from r4-pl, at a94de03. Not part of the suite.

web/ holds cases for tests/web: copy one into tests/web and run
TestWeb (go test ./tests -run TestWeb/<case>). r7pl_probe_test.go.txt goes
into pkg/dang as r7pl_probe_test.go; it fails on purpose to print its report.

At a94de03:
  r7pl_values, r7pl_emit_qualified, r7pl_join_if, r7pl_must_use_*: accepted,
    both backends agree (the must_use ones and join_if should be refused).
  r7pl_js_agree: accepted, interpreter and JS print different Floats.
  r7pl_emit_same_name, r7pl_emit_both_clauses: refused (valid programs).
  r7pl_join_list, r7pl_join_if_type: refused; the if join is an anonymous
    union the list literal refuses.
  r7pl_run_via_*: refused, as they should be.
