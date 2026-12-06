package dang

// Round 6 probes of the web target (implicit_query.go) against the JS
// backend. Not part of the suite: run.sh copies this file into pkg/dang and
// runs it.
//
// Each case is one expression, of a String, in a module declaring
// target = "web". It is checked and run by the interpreter (as dang <dir>
// and dang serve --server do) and compiled to JS and run under node (as
// dang serve and dang build do), and the two are compared: the verdict
// (does it check, does it compile), and what the expression makes. The
// report lists every case; `same` in the table says what was seen at
// 397a212, so that a change shows up as a failure.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/ioctx"
)

const r6Schema = `type Query {
  users(first: Int): [User!]!
  user(name: String!): User
  search(query: String!, status: Status): [Result!]!
  near(lat: Float!, lon: Float, tags: [String!], at: DateTime, filter: Filter): [User!]!
  serverName: String!
  big: Int!
  ratio: Float!
  ratios: [Float!]!
  matrix: [[Float!]!]!
  when: DateTime
  meta: JSON
}

type User {
  id: ID!
  name: String!
  rating: Float!
  status: Status!
  manager: User
  scores: [Float!]!
  grid: [[Float!]!]!
  age: Int
}

type Post {
  title: String!
}

union Result = User | Post

enum Status {
  UP
  DOWN
}

scalar DateTime
scalar JSON

input Filter {
  status: Status
  minRating: Float
  names: [String!]
  nested: Range
}

input Range {
  lo: Int!
  hi: Int
}

type Mutation {
  addUser(name: String!): User!
  createUser(input: CreateUserInput!): User!
  deleteUser(id: ID!): Boolean!
}

input CreateUserInput {
  name: String!
  email: String
  age: Int
  rating: Float
}
`

type r6Case struct {
	// decls are declared before the expression; expr is the String.
	decls, expr string
	// same says the two backends agreed at 397a212: on the verdict, and on
	// the value.
	same bool
}

// r6Resp is a response as a Dang string literal.
func r6Resp(json string) string { return strconv.Quote(json) }

var r6Cases = map[string]r6Case{
	// --- requests: the variables each backend encodes ---
	"req float":          {expr: `near(lat: 2.0, lon: 1.5, tags: ["a", "b"]).{{name}}.request`, same: true},
	"req float tiny":     {expr: `near(lat: 0.0000001).{{name}}.variables`, same: true},
	"req float huge":     {expr: `near(lat: 1.0e21).{{name}}.variables`, same: true},
	"req float computed": {decls: "let third = 1.0 / 3", expr: `near(lat: third * 3).{{name}}.variables`, same: true},
	"req string":         {expr: `user(name: "a\"b <c> & é 🎉").{{name}}.request`, same: true},
	"req null":           {decls: "let none: Int = null", expr: `users(first: none).{{name}}.variables`, same: true},
	"req enum":           {expr: `search(query: "z", status: Status.DOWN).{{ ... on User {{name}} }}.request`, same: true},
	"req scalar":         {expr: `near(lat: 1.0, at: "2026-01-01T00:00:00Z").{{name}}.variables`, same: true},
	"req input record":   {expr: `near(lat: 1.5, filter: {{status: Status.UP :: Status, minRating: 2.0 :: Float, names: null :: [String!], nested: null :: Range}}).{{name}}.variables`, same: true},
	"req input partial":  {expr: `near(lat: 1.5, filter: {{status: Status.UP}}).{{name}}.variables`, same: true},
	"req input ctor":     {expr: `near(lat: 1.5, filter: Filter(status: Status.UP)).{{name}}.variables`, same: false},
	"req in a block":     {expr: `["a", "b"].map { n => user(name: n).{{name}}.variables }.join(" ")`, same: true},
	"req chain":          {expr: `user(name: "x").manager.{{name, manager.{{name}}}}.request`, same: true},
	"req leaf via list":  {expr: `users.name.document`, same: true},

	// --- results: what each backend decodes of a response ---
	"res float leaf":     {expr: `toString(ratio.decode(` + r6Resp(`{"data":{"f0":2}}`) + `))`, same: true},
	"res float list":     {expr: `toString(ratios.decode(` + r6Resp(`{"data":{"f0":[1,2.5]}}`) + `))`, same: true},
	"res float matrix":   {expr: `toString(matrix.decode(` + r6Resp(`{"data":{"f0":[[1,2.5],[3]]}}`) + `))`, same: false},
	"res floats in rec":  {expr: `toString(users.{{name, rating, scores}}.decode(` + r6Resp(`{"data":{"f0":[{"name":"ann","rating":2,"scores":[1,2.5]}]}}`) + `))`, same: true},
	"res grid in rec":    {expr: `toString(users.{{grid}}.decode(` + r6Resp(`{"data":{"f0":[{"grid":[[1,2.5],[3]]}]}}`) + `))`, same: false},
	"res root record":    {expr: `toString(Test.{{ratio, ratios, matrix}}.decode(` + r6Resp(`{"data":{"f0":2,"f1":[1],"f2":[[1]]}}`) + `))`, same: false},
	"res float exponent": {expr: `toString(ratio.decode(` + r6Resp(`{"data":{"f0":1e3}}`) + `))`, same: true},
	"res int as 1.0":     {expr: `toString(users.{{age}}.decode(` + r6Resp(`{"data":{"f0":[{"age":1.0}]}}`) + `))`, same: true},
	"res int as 2.5":     {expr: `toString(users.{{age}}.decode(` + r6Resp(`{"data":{"f0":[{"age":2.5}]}}`) + `))`, same: false},
	"res int past 2^53":  {expr: `toString(big.decode(` + r6Resp(`{"data":{"f0":9007199254740993}}`) + `))`, same: false},
	"res null age":       {expr: `toString(users.{{name, age}}.decode(` + r6Resp(`{"data":{"f0":[{"name":"ann","age":null}]}}`) + `))`, same: true},
	"res scalar":         {expr: `toString(when.decode(` + r6Resp(`{"data":{"f0":"2026-01-01T00:00:00Z"}}`) + `))`, same: true},
	"res scalar number":  {expr: `toString(when.decode(` + r6Resp(`{"data":{"f0":12345}}`) + `))`, same: true},
	"res json scalar":    {expr: `toString(meta.decode(` + r6Resp(`{"data":{"f0":{"b":[true,null],"a":1.50}}}`) + `))`, same: true},
	"res id number":      {expr: `toString(users.{{id}}.decode(` + r6Resp(`{"data":{"f0":[{"id":5}]}}`) + `))`, same: false},
	"res enum unknown":   {expr: `toString(users.{{status}}.decode(` + r6Resp(`{"data":{"f0":[{"status":"SIDEWAYS"}]}}`) + `))`, same: false},
	"res null non-null":  {expr: `toString(users.{{name}}.decode(` + r6Resp(`{"data":{"f0":[{"name":null}]}}`) + `))`, same: false},
	"res key missing":    {expr: `toString(users.{{name}}.decode(` + r6Resp(`{"data":{"f0":[{}]}}`) + `))`, same: false},
	"res root missing":   {expr: `toString(users.{{name}}.decode(` + r6Resp(`{"data":{}}`) + `))`, same: true},
	"res union":          {expr: `toString(search(query: "z").{{ ... on User {{name}}, ... on Post {{title}} }}.decode(` + r6Resp(`{"data":{"f0":[{"__typename":"User","name":"ann"},{"__typename":"Post","title":"news"}]}}`) + `))`, same: true},
	"res union unknown":  {expr: `toString(search(query: "z").{{ ... on User {{name}}, ... on Post {{title}} }}.decode(` + r6Resp(`{"data":{"f0":[{"__typename":"Comment"}]}}`) + `))`, same: false},
	"res null chain":     {expr: `toString(user(name: "x").manager.name.decode(` + r6Resp(`{"data":{"f0":null}}`) + `))`, same: true},
	"res leaf via list":  {expr: `toString(users.name.decode(` + r6Resp(`{"data":{"f0":[{"name":"ann"}]}}`) + `))`, same: true},
	"res errors partial": {expr: `toString(users.{{name}}.decode(` + r6Resp(`{"data":{"f0":[]},"errors":[{"message":"partial"}]}`) + `))`, same: true},
	"res errors empty":   {expr: `toString(users.{{name}}.decode(` + r6Resp(`{"data":{"f0":[]},"errors":[]}`) + `))`, same: true},
	"res data null":      {expr: `toString(users.{{name}}.decode(` + r6Resp(`{"data":null}`) + `))`, same: true},
	"res not json":       {expr: `toString(users.{{name}}.decode("oops"))`, same: false},

	// --- mutations ---
	"mut request":      {expr: `Mutation.addUser(name: "x").{{id, name}}.request`, same: true},
	"mut qualified":    {expr: `Test.Mutation.deleteUser(id: "1").request`, same: true},
	"mut two roots":    {expr: `GraphQL.mutation { {{a: Mutation.addUser(name: "a").{{id}}, gone: Mutation.deleteUser(id: "1")}} }.request`, same: true},
	"mut selection":    {expr: `Test.Mutation.{{ a: addUser(name: "a").{{id}}, gone: deleteUser(id: "1") }}.document`, same: true},
	"mut result":       {expr: `toString(Mutation.addUser(name: "x").{{id, name, rating}}.decode(` + r6Resp(`{"data":{"f0":{"id":"7","name":"x","rating":3}}}`) + `))`, same: true},
	"mut bool result":  {expr: `toString(Test.Mutation.deleteUser(id: "1").decode(` + r6Resp(`{"data":{"f0":true}}`) + `))`, same: true},
	"mut input record": {expr: `Mutation.createUser(input: {{name: "n", email: null :: String, age: null :: Int, rating: 1.0 :: Float}}).{{id}}.variables`, same: true},
	"mut input ctor":   {expr: `Mutation.createUser(input: CreateUserInput(name: "n")).{{id}}.variables`, same: false},

	// --- an operation as a value ---
	"val toString":   {expr: `toString(serverName)`, same: true},
	"val template":   {expr: `"${users.{{name}}}"`, same: true},
	"val mutation":   {expr: `toString(Test.Mutation.deleteUser(id: "1"))`, same: true},
	"val equal":      {expr: `toString(serverName == serverName)`, same: true},
	"val unequal":    {expr: `toString(user(name: "a").{{name}} == user(name: "b").{{name}})`, same: true},
	"val in a list":  {expr: `toString([serverName, serverName].map { q => q.api })`, same: true},
	"val json":       {expr: `JSON.encode(serverName)`, same: false},
	"val json in":    {expr: `JSON.encode({{q: serverName, n: 1}})`, same: false},
	"val to js keys": {expr: `toString({{q: serverName}})`, same: true},

	// --- the verdict: where a query may be written ---
	"at default arg":   {decls: "let f(q: GraphQL.Query[String!]! = serverName): String! { q.document }", expr: `f()`, same: true},
	"at field default": {decls: "type S {\n  q: GraphQL.Query[String!]! = serverName\n}", expr: `S().q.document`, same: true},
	"at static":        {decls: "type S {\n  self {\n    q: GraphQL.Query[String!]! = serverName\n  }\n}", expr: `S.q.document`, same: true},
	"at top level":     {decls: "let q = users.{{name}}", expr: `q.document`, same: true},
	"at rescue":        {expr: `toString(serverName.decode("oops")) rescue { e: Error! => "rescued" }`, same: true},
	"at fragment":      {decls: "fragment Named on User {{name, status}}\n\nlet show(u: Named): String! { if (u == null) { \"nobody\" } else { \"${u.name} ${toString(u.status)}\" } }", expr: `show(user(name: "x").{{...Named}}.decode(` + r6Resp(`{"data":{"f0":{"name":"ann","status":"UP"}}}`) + `))`, same: true},
	"at enum":          {expr: `toString(Status.UP) + toString(Status.values.length)`, same: true},
	"handle held":      {decls: "let u = user(name: \"x\")", expr: `"held"`, same: true},
	"run":              {expr: `GraphQL.run(serverName)`, same: true},

	// --- the verdict: what else the JS backend lacks ---
	"js yaml":        {expr: `toString(YAML.encode({{a: 1}}))`, same: false},
	"js toml static": {expr: `toString(TOML.decode("a = 1"))`, same: false},
	"js big literal": {expr: `toString(9223372036854775807)`, same: false},
	"js from yaml":   {decls: "type Doc {\n  a: Int!\n}", expr: `toString((YAML.decode("a: 1") :: Doc!).a)`, same: false},
}

// r6Run checks and runs a case in both backends: each one's value, or its
// error.
func r6Run(t *testing.T, node string, tc r6Case) (interp, js string) {
	t.Helper()
	program := "import Test\n\n" + tc.decls + "\n\npub out: String! {\n  " + tc.expr + "\n}\n"
	files := func(main string) string {
		return writeFiles(t, map[string]string{
			"dang.toml":       "target = \"web\"\n\n[imports.Test]\nschema = \"schema.graphqls\"\n",
			"schema.graphqls": r6Schema,
			"main.dang":       main,
		})
	}
	clean := func(s string) string {
		s = ansiCodes.ReplaceAllString(strings.TrimSpace(s), "")
		if i := strings.Index(s, "\n"); i >= 0 {
			s = s[:i]
		}
		return s
	}

	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	dir := files(program + "\nprint(out rescue {\n  e: Error! => \"raised: ${e.message}\"\n})\n")
	if err := RunFile(ctx, filepath.Join(dir, "main.dang"), false); err != nil {
		interp = "REFUSED: " + clean(err.Error())
	} else {
		interp = strings.TrimSpace(out.String())
	}

	jsDir := files(program)
	code, err := CompileJS(context.Background(), filepath.Join(jsDir, "main.dang"), JSOptions{})
	if err != nil {
		msg := err.Error()
		if strings.HasPrefix(msg, "js: unsupported:") {
			// The backend's own refusal: the checker let it through.
			msg = "BACKEND " + strings.Join(strings.Fields(strings.TrimPrefix(msg, "js: unsupported:")), " ")
			return interp, "REFUSED: " + msg
		}
		return interp, "REFUSED: " + clean(msg)
	}
	bundle := filepath.Join(jsDir, "main.js")
	if err := os.WriteFile(bundle, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := exec.Command(node, "-e", `const D = require(process.argv[1]);
try {
  const v = D.out;
  console.log(typeof v === "function" ? v() : v);
} catch (e) {
  console.log("raised: " + (e.value ? e.value.message : e.message));
}`, bundle).CombinedOutput()
	if err != nil {
		return interp, "NODE FAILED: " + clean(string(got))
	}
	return interp, strings.TrimSpace(string(got))
}

func TestRound6BackendsAgree(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	names := make([]string, 0, len(r6Cases))
	for name := range r6Cases {
		names = append(names, name)
	}
	sort.Strings(names)
	differ := 0
	for _, name := range names {
		tc := r6Cases[name]
		interp, js := r6Run(t, node, tc)
		same := interp == js
		mark := "same"
		if !same {
			mark = "DIFF"
			differ++
		}
		clip := func(s string) string {
			if len(s) > 330 {
				s = s[:330] + "…"
			}
			return s
		}
		if same {
			t.Logf("%s %-20s %s", mark, name, clip(interp))
		} else {
			t.Logf("%s %-20s\n      interpreter: %s\n      js:          %s", mark, name, clip(interp), clip(js))
		}
		if same != tc.same {
			t.Errorf("%s: the backends agreeing is %v, and was %v at 397a212", name, same, tc.same)
		}
	}
	t.Errorf("%d of %d cases differ", differ, len(names))
}
