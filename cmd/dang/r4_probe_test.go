package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// r4 probes (round 7 review): each case checks or builds a variant of
// demos/live/reviewapp, or of the tutorial's apps, and reports what it
// said. The test always fails so that the go test output carries them.

func r4Copy(t *testing.T, src string, patch map[string]func(string) string) string {
	t.Helper()
	gql, err := filepath.Abs("../../tests/gqlserver")
	require.NoError(t, err)
	gql = filepath.ToSlash(gql)
	dst := t.TempDir()
	require.NoError(t, filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s := string(b)
		for _, up := range []string{"../../../../tests/gqlserver", "../../../tests/gqlserver", "../../tests/gqlserver"} {
			s = strings.ReplaceAll(s, up, gql)
		}
		if f, ok := patch[filepath.ToSlash(rel)]; ok {
			s = f(s)
			if s == "" {
				return nil
			}
		}
		return os.WriteFile(filepath.Join(dst, rel), []byte(s), 0o644)
	}))
	return dst
}

func r4Replace(old, new string) func(string) string {
	return func(s string) string {
		if !strings.Contains(s, old) {
			panic("r4: not found: " + old)
		}
		return strings.Replace(s, old, new, 1)
	}
}

func r4Drop(string) string { return "" }

func r4Say(err error) string {
	if err == nil {
		return "OK (no error)"
	}
	return err.Error()
}

const r4LoadArm = "        emit fetch(allUsers).map { us => Loaded(us) }.rescuing { e => Failed(e.message) }\n"

func TestR4Probes(t *testing.T) {
	app := "../../demos/live/reviewapp"
	var report strings.Builder
	say := func(name, what string) { report.WriteString("\n### " + name + "\n" + what + "\n") }
	js := func(dir string) error {
		return build("--target", "js", dir, "-o", filepath.Join(t.TempDir(), "out.js"))
	}

	// The ported app.
	dir := r4Copy(t, app, nil)
	say("reviewapp check", r4Say(check(dir)))
	say("reviewapp build js", r4Say(js(dir)))
	say("reviewapp cli check", r4Say(check(filepath.Join(dir, "cli", "list.dang"))))

	// Round-6 defect 3: the library's GraphQL import not repeated.
	dir = r4Copy(t, app, map[string]func(string) string{
		"dang.toml": func(s string) string { return s[:strings.Index(s, "# The API those")] },
		"main.dang": func(s string) string {
			s = r4Replace("import Test\n", "")(s)
			return r4Replace("send(Mutation.deleteUser(id: r.id))", "send(removeUser(r.id))")(s)
		},
	})
	say("undeclared library import: check", r4Say(check(dir)))
	say("undeclared library import: build js", r4Say(js(dir)))
	say("undeclared library import: build web", r4Say(build("--target", "web", dir, "-o", t.TempDir())))

	// A library whose schema path is wrong (one ../ short), from the app and
	// from the script.
	dir = r4Copy(t, app, map[string]func(string) string{
		"users/dang.toml": func(s string) string { return strings.ReplaceAll(s, "tests/gqlserver", "nowhere/gqlserver") },
	})
	say("library schema path wrong: app", r4Say(check(dir)))
	say("library schema path wrong: script", r4Say(check(filepath.Join(dir, "cli", "list.dang"))))

	// Round-6 defect 4: age: null in an input record.
	dir = r4Copy(t, app, map[string]func(string) string{
		"users/users.dang": r4Replace("CreateUserInput(name: name, email: email)", "{{name, email, age: null}}"),
	})
	say("age: null in a record", r4Say(check(dir)))
	dir = r4Copy(t, app, map[string]func(string) string{
		"users/users.dang": r4Replace("CreateUserInput(name: name, email: email)", "{{name, email}}"),
	})
	say("record without age", r4Say(check(dir)))
	dir = r4Copy(t, app, map[string]func(string) string{
		"users/users.dang": r4Replace("CreateUserInput(name: name, email: email)", "CreateUserInput(name: name, email: email, age: null)"),
	})
	say("constructor with age: null", r4Say(check(dir)))
	say("constructor with age: null, js", r4Say(js(dir)))

	// Round-6 defect 5: a script under the web dang.toml.
	dir = r4Copy(t, app, map[string]func(string) string{"cli/dang.toml": r4Drop})
	say("script under web dang.toml", r4Say(check(filepath.Join(dir, "cli", "list.dang"))))

	// Round-6 defect 2: built and dropped.
	for name, body := range map[string]string{
		"dropped: bare mutation as arm":   "        Mutation.deleteUser(id: \"User:2\")\n",
		"dropped: mutation in if":         "        if (rows.isEmpty) { Mutation.deleteUser(id: \"User:2\") }\n        rows = []\n",
		"dropped: send without emit":      "        send(Mutation.deleteUser(id: \"User:2\")).map { gone => Loaded([]) }\n        rows = []\n",
		"dropped: fetch without emit":     "        fetch(allUsers).map { us => Loaded(us) }\n        rows = []\n",
		"dropped: fetch as arm's last":    "        fetch(allUsers).map { us => Loaded(us) }\n",
		"dropped: library mutation as arm": "        addUser(\"x\", \"y\")\n",
	} {
		dir = r4Copy(t, app, map[string]func(string) string{"main.dang": r4Replace(r4LoadArm, body)})
		say(name, r4Say(check(dir)))
	}

	// Node: the schema's import before HTML.
	dir = r4Copy(t, app, map[string]func(string) string{
		"main.dang": r4Replace("import HTML\nimport Live\n\nimport Test\nimport Users\n", "import Test\nimport Users\nimport HTML\nimport Live\n"),
	})
	say("Node with Test imported first", r4Say(check(dir)))
	// What dang fmt does to the app's imports.
	dir = r4Copy(t, app, nil)
	fmtc := fmtCmd()
	fmtc.SetArgs([]string{"-w", filepath.Join(dir, "main.dang")})
	ferr := fmtc.ExecuteContext(context.Background())
	b, _ := os.ReadFile(filepath.Join(dir, "main.dang"))
	say("dang fmt -w main.dang", r4Say(ferr)+"\n"+string(b[:120])+"\n... then check: "+r4Say(check(dir)))

	// Tutorial step 2 with step 1's view type.
	dir = r4Copy(t, "../../demos/tutorial/2-query", map[string]func(string) string{
		"main.dang": r4Replace("view: HTML.Node[Msg!]!", "view: Node[Msg!]!"),
	})
	say("tutorial 2 with Node", r4Say(check(dir)))
	// Tutorial step 3 without emit.
	dir = r4Copy(t, "../../demos/tutorial/3-mutation", map[string]func(string) string{
		"main.dang": r4Replace("emit mutate {", "mutate {"),
	})
	say("tutorial 3 without emit", r4Say(check(dir)))
	// Tutorial step 3 holding the mutation's id with !.
	dir = r4Copy(t, "../../demos/tutorial/3-mutation", map[string]func(string) string{
		"main.dang": r4Replace(".{{id}}\n", ".id\n"),
	})
	say("tutorial 3 selecting .id", r4Say(check(dir)))
	say("tutorial 2 build web", r4Say(build("--target", "web", r4Copy(t, "../../demos/tutorial/2-query", nil), "-o", t.TempDir())))

	// Held mutations in the script (script target).
	for name, body := range map[string]string{
		"script: held mutation then read":  "let renamed(id: ID!): String {\n  let u = Mutation.updateUser(id: id, input: UpdateUserInput(name: \"Ada L\"))\n  u.name\n}\n",
		"script: mutation ! then field":    "let renamed(id: ID!): String! {\n  Mutation.updateUser(id: id, input: UpdateUserInput(name: \"Ada L\"))!.name\n}\n",
		"script: mutation field then !":    "let renamed(id: ID!): String! {\n  Mutation.updateUser(id: id, input: UpdateUserInput(name: \"Ada L\")).name!\n}\n",
		"script: mutation ?? fallback":     "let renamed(id: ID!): String! {\n  Mutation.updateUser(id: id, input: UpdateUserInput(name: \"Ada L\")).name ?? \"gone\"\n}\n",
		"script: mutation selected record": "let renamed(id: ID!): String! {\n  let u = Mutation.updateUser(id: id, input: UpdateUserInput(name: \"Ada L\")).{{name}}\n  if (u == null) { \"gone\" } else { u.name }\n}\n",
	} {
		dir = r4Copy(t, app, map[string]func(string) string{
			"cli/dang.toml":  func(s string) string { return s + "\n[imports.Test]\nschema = \"../../../../tests/gqlserver/schema.graphqls\"\n" },
			"cli/list.dang": func(s string) string { return "import Test\n" + s + "\n" + body },
		})
		// The cli dang.toml was patched after the path rewrite: fix it here.
		toml := filepath.Join(dir, "cli", "dang.toml")
		tb, _ := os.ReadFile(toml)
		gql, _ := filepath.Abs("../../tests/gqlserver")
		os.WriteFile(toml, []byte(strings.ReplaceAll(string(tb), "../../../../tests/gqlserver", filepath.ToSlash(gql))), 0o644)
		say(name, r4Say(check(filepath.Join(dir, "cli", "list.dang"))))
	}

	t.Error(report.String())
}
