package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"

	"github.com/charmbracelet/fang"
	"github.com/creachadair/jrpc2"
	"github.com/creachadair/jrpc2/channel"
	"github.com/spf13/cobra"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
	"github.com/vito/dang/v2/pkg/lsp"
)

// Config holds the application configuration
type Config struct {
	Debug      bool
	DebugAddr  string
	ClearCache bool
	File       string
	LSP        bool
	LSPLogFile string
	CPUProfile string
	// Target, when set, is the target to check and run File for (web or
	// script), in place of the one its dang.toml declares.
	Target string
}

func main() {
	var cfg Config

	// Create the root command
	rootCmd := &cobra.Command{
		Use:   "dang [flags] [file|directory]",
		Short: "Dang language interpreter",
		Long: `Dang is a statically typed language for scripting GraphQL APIs.

Its types and functions are loaded directly from each API's schema, so
scripts are type-checked against the services they call, with no codegen
step in between.`,
		Example: `  # Run a Dang script
  dang script.dang

  # Run all .dang files in a directory as a module
  dang ./my-module

  # Start interactive REPL
  dang

  # Run with debug logging enabled
  dang --debug script.dang

  # Check and run a library for the web target its dang.toml doesn't declare
  dang --target web ./my-library`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Start CPU profile if requested.
			if cfg.CPUProfile != "" {
				f, err := os.Create(cfg.CPUProfile)
				if err != nil {
					return fmt.Errorf("create CPU profile: %w", err)
				}
				defer f.Close() //nolint:errcheck
				if err := pprof.StartCPUProfile(f); err != nil {
					return fmt.Errorf("start CPU profile: %w", err)
				}
				defer pprof.StopCPUProfile()
			}

			// Start debug HTTP server if requested.
			if cfg.DebugAddr != "" {
				if err := setupDebugHandlers(cfg.DebugAddr); err != nil {
					return fmt.Errorf("setup debug handlers: %w", err)
				}
			}

			if cfg.Target != "" && (cfg.LSP || len(args) == 0) {
				return fmt.Errorf("--target checks the file or directory it is given: dang --target %s <path>", cfg.Target)
			}

			// Handle LSP mode first
			if cfg.LSP {
				return runLSP(cmd.Context(), cfg)
			}

			// Handle cache clearing first
			if cfg.ClearCache {
				if err := dang.ClearSchemaCache(); err != nil {
					return fmt.Errorf("failed to clear cache: %w", err)
				}
				fmt.Println("Schema cache cleared successfully")
				return nil
			}

			if len(args) == 1 {
				cfg.File = args[0]
				return run(cmd.Context(), cfg)
			} else {
				return runREPL(cmd.Context(), cfg)
			}
		},
	}

	// Add flags
	rootCmd.Flags().BoolVarP(&cfg.Debug, "debug", "d", false, "Enable debug logging")
	rootCmd.Flags().StringVar(&cfg.DebugAddr, "debug-addr", "", "Serve debug/pprof handlers on this address (e.g. localhost:6060)")
	rootCmd.Flags().BoolVar(&cfg.ClearCache, "clear-cache", false, "Clear GraphQL schema cache and exit")
	rootCmd.Flags().BoolVar(&cfg.LSP, "lsp", false, "Run in Language Server Protocol mode")
	rootCmd.Flags().StringVar(&cfg.LSPLogFile, "lsp-log-file", "", "Path to LSP log file (stderr if not specified)")
	rootCmd.Flags().StringVar(&cfg.CPUProfile, "cpuprofile", "", "Write CPU profile to file")
	rootCmd.Flags().StringVar(&cfg.Target, "target", "", "Check and run the path for this target (web or script) instead of the one its dang.toml declares")

	// Add subcommands
	rootCmd.AddCommand(fmtCmd())
	rootCmd.AddCommand(initCmd())
	rootCmd.AddCommand(migrateCmd())
	rootCmd.AddCommand(buildCmd())
	rootCmd.AddCommand(serveCmd())

	// Use fang for styled execution with enhanced features
	ctx := context.Background()
	ctx = ioctx.StdoutToContext(ctx, os.Stdout)
	ctx = ioctx.StderrToContext(ctx, os.Stderr)
	version, commit := versionInfo()
	if err := fang.Execute(ctx, rootCmd,
		fang.WithVersion(version),
		fang.WithCommit(commit),
		fang.WithErrorHandler(func(w io.Writer, styles fang.Styles, err error) {
			_, _ = fmt.Fprintln(w, err.Error())
		}),
	); err != nil {
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg Config) error {
	// Set up slog with appropriate level
	level := slog.LevelInfo
	if cfg.Debug {
		level = slog.LevelDebug
	}

	handler := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: level,
	})
	logger := slog.New(handler)
	slog.SetDefault(logger)

	switch cfg.Target {
	case "":
	case "web":
		ctx = dang.ContextOverridingTarget(ctx, dang.TargetWeb)
	case "script":
		ctx = dang.ContextOverridingTarget(ctx, "")
	default:
		return fmt.Errorf("unknown target %q (web and script are supported)", cfg.Target)
	}

	// Check if the path is a directory or file
	fileInfo, err := os.Stat(cfg.File)
	if err != nil {
		return fmt.Errorf("failed to access path %s: %w", cfg.File, err)
	}

	if fileInfo.IsDir() {
		// Evaluate directory as a module
		if _, err := dang.RunDir(ctx, cfg.File, cfg.Debug); err != nil {
			return err
		}
	} else {
		// Evaluate single file
		if err := dang.RunFile(ctx, cfg.File, cfg.Debug); err != nil {
			return err
		}
	}

	return nil
}

func runREPL(ctx context.Context, cfg Config) error {
	// Set up slog with appropriate level
	level := slog.LevelInfo
	if cfg.Debug {
		level = slog.LevelDebug
	}

	handler := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: level,
	})
	logger := slog.New(handler)
	slog.SetDefault(logger)

	// Set up service registry for service-based imports
	services := &dang.ServiceRegistry{}
	defer services.StopAll()
	ctx = dang.ContextWithServices(ctx, services)

	cwd, _ := os.Getwd()
	moduleDir := dang.FindDaggerModule(cwd)

	return runREPLTUI(ctx, moduleDir, cfg.Debug)
}

func runLSP(ctx context.Context, cfg Config) error {
	// Set up logging
	var logDest io.Writer
	if cfg.LSPLogFile != "" {
		logFile, err := os.Create(cfg.LSPLogFile)
		if err != nil {
			return fmt.Errorf("open lsp log: %w", err)
		}
		defer logFile.Close() //nolint:errcheck
		logDest = logFile
	} else {
		logDest = os.Stderr
	}

	level := slog.LevelInfo
	if cfg.Debug {
		level = slog.LevelDebug
	}

	logHandler := slog.NewTextHandler(logDest, &slog.HandlerOptions{
		Level: level,
	})
	logger := slog.New(logHandler)
	slog.SetDefault(logger)

	logger.InfoContext(ctx, "starting LSP server")

	// Set up service registry for service-based imports
	services := &dang.ServiceRegistry{}
	defer services.StopAll()
	ctx = dang.ContextWithServices(ctx, services)

	handler := lsp.NewHandler(ctx)
	srv := jrpc2.NewServer(handler, &jrpc2.ServerOptions{
		AllowPush: true,
		Logger:    func(text string) { logger.Debug(text) },
	})

	// Store server reference in handler for callbacks
	handler.SetServer(srv)

	// Start handling requests
	srv.Start(channel.LSP(stdrwc{}, stdrwc{}))

	logger.InfoContext(ctx, "LSP server closed", "error", srv.Wait())
	return nil
}

type stdrwc struct{}

func (stdrwc) Read(p []byte) (int, error) {
	return os.Stdin.Read(p)
}

func (stdrwc) Write(p []byte) (int, error) {
	return os.Stdout.Write(p)
}

func (stdrwc) Close() error {
	if err := os.Stdin.Close(); err != nil {
		return err
	}
	return os.Stdout.Close()
}

func fmtCmd() *cobra.Command {
	var (
		write bool
		list  bool
	)

	cmd := &cobra.Command{
		Use:   "fmt [flags] [path...]",
		Short: "Format Dang source files",
		Long: `Format Dang source files in the canonical style, printing the result to
stdout unless -w or -l is given. Directories are scanned for .dang files
(non-recursively).`,
		Example: `  # Format a file and print to stdout
  dang fmt script.dang

  # Format a file in place
  dang fmt -w script.dang

  # Format all .dang files in a directory
  dang fmt -w ./my-module

  # List files that need formatting
  dang fmt -l ./my-module`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runFmt(args, write, list)
		},
	}

	cmd.Flags().BoolVarP(&write, "write", "w", false, "Write result to source file instead of stdout")
	cmd.Flags().BoolVarP(&list, "list", "l", false, "List files that would be formatted")

	return cmd
}

func runFmt(paths []string, write, list bool) error {
	var files []string

	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("accessing %s: %w", path, err)
		}

		if info.IsDir() {
			// Find all .dang files in directory
			entries, err := os.ReadDir(path)
			if err != nil {
				return fmt.Errorf("reading directory %s: %w", path, err)
			}
			for _, entry := range entries {
				if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".dang") {
					files = append(files, path+"/"+entry.Name())
				}
			}
		} else {
			files = append(files, path)
		}
	}

	for _, file := range files {
		if err := formatFile(file, write, list); err != nil {
			return fmt.Errorf("formatting %s: %w", file, err)
		}
	}

	return nil
}

func formatFile(path string, write, list bool) error {
	source, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	version, err := dang.VersionForDir(context.Background(), filepath.Dir(path))
	if err != nil {
		return err
	}

	formatted, err := dang.FormatFileWithVersion(source, version)
	if err != nil {
		return err
	}

	// Check if file changed
	changed := string(source) != formatted

	if list && !write {
		if changed {
			fmt.Println(path)
		}
		return nil
	}

	if write {
		if changed {
			if err := os.WriteFile(path, []byte(formatted), 0644); err != nil {
				return err
			}
			if list {
				fmt.Println(path)
			}
		}
		return nil
	}

	// Print to stdout
	fmt.Print(formatted)
	return nil
}
