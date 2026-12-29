package main

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/vito/dang/v2/pkg/web"
)

func serveCmd() *cobra.Command {
	var opts web.Options
	cmd := &cobra.Command{
		Use:   "serve [flags] [directory]",
		Short: "Serve a Dang web app over HTTP (experimental)",
		Long: `Serve the web app in a directory (default: the current one): a Dang
module defining app, a Runtime of the Web module, e.g.

  let app = start(App, init: Load)

The web target, dang serve included, is experimental: it may change in any
release.

By default the app is compiled to JavaScript and runs in the browser: the
page loads it as app.js, and events never leave the page. The app's GraphQL
queries post to the server, which sends them on with the endpoint and
credentials its dang.toml configures, so the browser never sees them. It
must configure every GraphQL import queried by the app or a module it imports.

With --server, each visitor's runtime runs on the server instead: the
browser sends it each event, and it answers with the new view.

In both modes the app is built for the web target: a GraphQL expression in
it describes a query, which the server sends, rather than running one. An
app that imports GraphQL must declare the target in its dang.toml
(target = "web"), where dang <dir> and the editor read it.

The page is styled with the directory's style.css, or a default.

The build is a production one by default; --dev makes a development build,
which deep-freezes the values handed to @js bindings, and logs every event
the server handles.

An app that queries no GraphQL needs no server: dang build --target web
writes it as a static site.`,
		Example: `  dang serve demos/web/todo
  dang serve --server --addr :8080 demos/web/counters
  GITHUB_TOKEN="$(gh auth token)" dang serve demos/ghdash`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			noteWebTarget(cmd.ErrOrStderr())
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// The first signal shuts down; a second one kills.
			go func() {
				<-ctx.Done()
				stop()
			}()
			return web.Serve(ctx, dir, opts)
		},
	}
	cmd.Flags().StringVar(&opts.Addr, "addr", "localhost:8080", "address to listen on")
	cmd.Flags().BoolVar(&opts.Server, "server", false, "run each visitor's runtime on the server instead of compiling the app to JS")
	cmd.Flags().BoolVar(&opts.Dev, "dev", false, "development build: deep-freeze the values passed to @js bindings, and log every event")
	cmd.Flags().DurationVar(&opts.GraphQLTTL, "graphql-ttl", 0, "how long to keep a GraphQL query's response for every page asking the same (compiled to JS); a mutation's is never kept")
	return cmd
}
