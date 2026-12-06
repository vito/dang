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
its top level nor an imported module's. Its dang.toml imports are resolved
as the editor resolves them, to read their schemas: an import with a service
or dagger command and no schema file starts that command and introspects
it, which a schema file avoids. Errors are printed as dang <path>
prints them, and any error exits non-zero. Warnings found while checking,
such as a rescue that can never fire, are printed too, to stderr, and don't
fail the check; a deprecated builtin's comes when the call runs, or from
the editor.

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
			if target == "web" || (target == "" && declaresWebTarget(args[0])) {
				noteWebTarget(cmd.ErrOrStderr())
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
