package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/vito/dang/v2/pkg/dang"
)

func buildCmd() *cobra.Command {
	var target, out, global string
	var allowUnsupported, dev bool
	cmd := &cobra.Command{
		Use:   "build --target js [flags] <file|directory>",
		Short: "Compile a Dang module to another target (experimental: js)",
		Long: `Compile a type-checked Dang module, and the native Dang modules it
imports, to a single JavaScript file. The file assigns the module's public
declarations to a global (Dang by default; also module.exports under node).

Functions marked @js(module: ...) (from import JS) call the named export of
that JS module, which is inlined into the output. The build is a production
one by default; --dev makes a development build, which deep-freezes the
values handed to @js bindings, so a binding mutating its input throws.

The JS backend is experimental: constructs it can't compile yet are
reported, and with --allow-unsupported compiled to raise when reached.`,
		Example: `  dang build --target js tests/test_numeric.dang -o numeric.js`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if target != "js" {
				return fmt.Errorf("unknown target %q (js is supported)", target)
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
			if out == "" || out == "-" {
				_, err = fmt.Fprint(cmd.OutOrStdout(), js)
				return err
			}
			return os.WriteFile(out, []byte(js), 0o644)
		},
	}
	cmd.Flags().StringVar(&target, "target", "js", "compilation target: js (a JavaScript file)")
	cmd.Flags().StringVarP(&out, "output", "o", "", "output file (default stdout)")
	cmd.Flags().StringVar(&global, "global", "Dang", "global variable the exports are assigned to")
	cmd.Flags().BoolVar(&allowUnsupported, "allow-unsupported", false, "emit code raising at runtime for unsupported constructs instead of failing")
	cmd.Flags().BoolVar(&dev, "dev", false, "development build: deep-freeze the values passed to @js bindings")
	return cmd
}
