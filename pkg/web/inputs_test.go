package web

import (
	"context"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// An app's input objects get one verdict from every way of checking it:
// the host compiling it to JS, the host loading it on the server, and
// `dang <dir>`. Each was accepted by the last two and refused by the first
// as an unresolved name (round 6, r6-fresh); the records needed a cast on
// every nullable field and printed the input's own shape as the mismatch.
func TestWebInputs(t *testing.T) {
	for name, tc := range map[string]struct{ update, want string }{
		"input constructor in a mutation": {
			update: `emit send(Mutation.createUser(input: CreateUserInput(name: msg, email: msg)).{{id}}).map { u => msg }.attempt(onSuccess: { s => s }, onError: { e => e.message })`,
		},
		"input constructor in a query": {
			update: `emit fetch(sortedUsers(sort: UserSort(field: NAME, direction: ASC)).{{name}}).map { us => msg }.attempt(onSuccess: { s => s }, onError: { e => e.message })`,
		},
		"qualified input constructor": {
			update: `emit send(Mutation.updateUser(id: msg :: ID!, input: Test.UpdateUserInput(name: msg)).{{name}}).map { u => msg }.attempt(onSuccess: { s => s }, onError: { e => e.message })`,
		},
		"bare enums in an input record": {
			update: `emit fetch(sortedUsers(sort: {{field: NAME, direction: ASC}}).{{name}}).map { us => msg }.attempt(onSuccess: { s => s }, onError: { e => e.message })`,
		},
		"input record, bare nulls": {
			update: `emit send(Mutation.updateUser(id: msg :: ID!, input: {{name: msg, email: null, age: null}}).{{name}}).map { u => msg }.attempt(onSuccess: { s => s }, onError: { e => e.message })`,
		},
		"input record, literal for nullable": {
			update: `emit send(Mutation.createUser(input: {{name: msg, email: msg, age: 3}}).{{id}}).map { u => msg }.attempt(onSuccess: { s => s }, onError: { e => e.message })`,
		},
		"input record, partial": {
			update: `emit send(Mutation.updateUser(id: msg :: ID!, input: {{name: msg}}).{{name}}).map { u => msg }.attempt(onSuccess: { s => s }, onError: { e => e.message })`,
		},
		"input record, a required field left out": {
			update: `emit send(Mutation.createUser(input: {{name: msg}}).{{id}}).map { u => msg }.attempt(onSuccess: { s => s }, onError: { e => e.message })`,
			want:   `missing field "email", which Test.CreateUserInput requires`,
		},
		"input record, a field of another type": {
			update: `emit send(Mutation.createUser(input: {{name: msg, email: msg, age: msg}}).{{id}}).map { u => msg }.attempt(onSuccess: { s => s }, onError: { e => e.message })`,
			want:   `field "age": cannot use String! as Int`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := hostApp(t, "target = \"web\"\n", tc.update)
			js, server := hostErrors(t, dir)
			run := ""
			if _, err := dang.RunDir(context.Background(), dir, false); err != nil {
				run = err.Error()
			}
			if tc.want == "" && js != "" {
				t.Errorf("refused:\n%s", js)
			}
			if !strings.Contains(js, tc.want) {
				t.Errorf("missing %q in:\n%s", tc.want, js)
			}
			if js != server || js != run {
				t.Errorf("the verdicts differ:\n js: %s\n server: %s\n dang <dir>: %s", js, server, run)
			}
		})
	}
}
