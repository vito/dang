package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/live"
)

func buildCmd() *cobra.Command {
	var target, out, global string
	var allowUnsupported, dev bool
	cmd := &cobra.Command{
		Use:   "build --target js|web [flags] <file|directory>",
		Short: "Compile a Dang module to another target (experimental: js, web)",
		Long: `Compile a type-checked Dang module, and the native Dang modules it
imports, to a single JavaScript file. The file assigns the module's public
declarations to a global (Dang by default; also module.exports under node).

Functions marked @js(module: ...) (from import JS) call the named export of
that JS module, which is inlined into the output. The build is a production
one by default; --dev makes a development build, which deep-freezes the
values handed to @js bindings, so a binding mutating its input throws.

With --target web, the module is a live app (see dang serve), written to the
directory -o names as a static site: index.html, the app compiled to JS as
app.js, the script running it as client.js, and the directory's style.css,
or a default. Any static file server can serve it, from any path. An app
querying or mutating GraphQL is refused: its requests need dang serve,
which holds the credentials. The web target, --target web included, is
experimental: it may change in any release.

Either way the module is built for the web target: nothing compiled to JS
waits for a response, so a GraphQL expression describes a query or a
mutation, which a host sends, instead of running one. A module that imports
GraphQL must declare the target in its dang.toml (target = "web"), where
dang <dir> and the editor read it.

The JS backend is experimental: constructs it can't compile yet are
reported, and with --allow-unsupported compiled to raise when reached.`,
		Example: `  dang build --target js demos/live/todo -o todo.js
  dang build --target web demos/live/todo -o site`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			web := target == "web"
			if target != "js" && !web {
				return fmt.Errorf("unknown target %q (js and web are supported)", target)
			}
			if web && (out == "" || out == "-") {
				return fmt.Errorf("--target web writes a directory: name it with -o")
			}
			if web && global != "Dang" {
				return fmt.Errorf("--target web needs the global Dang, which the page's script runs")
			}
			if web {
				noteWebTarget(cmd.ErrOrStderr())
			}
			js, err := dang.CompileJS(cmd.Context(), args[0], dang.JSOptions{Global: global, Dev: dev})
			var unsupported *dang.JSCompileError
			if errors.As(err, &unsupported) && allowUnsupported {
				fmt.Fprintln(os.Stderr, err)
				js, err = unsupported.Output, nil
			}
			if err != nil {
				return err
			}
			if web {
				return live.WriteSite(args[0], js, out)
			}
			if out == "" || out == "-" {
				_, err = fmt.Fprint(cmd.OutOrStdout(), js)
				return err
			}
			return os.WriteFile(out, []byte(js), 0o644)
		},
	}
	cmd.Flags().StringVar(&target, "target", "js", "compilation target: js (a JavaScript file) or web (a live app's static site)")
	cmd.Flags().StringVarP(&out, "output", "o", "", "output file (default stdout); with --target web, the site's directory")
	cmd.Flags().StringVar(&global, "global", "Dang", "global variable the exports are assigned to")
	cmd.Flags().BoolVar(&allowUnsupported, "allow-unsupported", false, "emit code raising at runtime for unsupported constructs instead of failing")
	cmd.Flags().BoolVar(&dev, "dev", false, "development build: deep-freeze the values passed to @js bindings")
	return cmd
}
