package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/vito/dang/v2/pkg/dang"
)

func checkCmd() *cobra.Command {
	var target string
	cmd := &cobra.Command{
		Use:   "check [--target web|script] <file|directory>",
		Short: "Type-check a Dang module without running it",
		Long: `Type-check a Dang script, or a directory of .dang files as one module,
the way dang <path> checks it before running it, and run nothing: neither
its top level nor an imported module's. A schema import still loads its
schema, which may introspect its service. Errors are printed as dang <path>
prints them, and any error exits non-zero; warnings, such as a deprecated
builtin's, come when the code runs, or from the editor.

The module is checked for the target its dang.toml declares, unless --target
names another: web, where a GraphQL expression describes a query or a
mutation instead of running one, or script, no target, where GraphQL runs as
it reads. A library's author checks it for the apps that will import it with
--target web, whatever its own dang.toml declares, which is left as it is.
Unrelated to dang build --target js|web, which picks what to write.`,
		Example: `  dang check ./my-module
  dang check script.dang
  dang check --target web ./my-library`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			switch target {
			case "":
			case "web":
				ctx = dang.ContextOverridingTarget(ctx, dang.TargetWeb)
			case "script":
				ctx = dang.ContextOverridingTarget(ctx, "")
			default:
				return fmt.Errorf("unknown target %q (web and script are supported)", target)
			}
			info, err := os.Stat(args[0])
			if err != nil {
				return fmt.Errorf("failed to access path %s: %w", args[0], err)
			}
			if info.IsDir() {
				return dang.CheckDir(ctx, args[0])
			}
			return dang.CheckFile(ctx, args[0])
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "check for this target (web or script) instead of the one dang.toml declares")
	return cmd
}
