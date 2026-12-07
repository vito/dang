package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Khan/genqlient/graphql"
	"github.com/vito/dang/v2/pkg/dang"
)

// CheckApp returns the check that every command running or building a web app
// makes of its module, once it type-checks (dang.JSOptions.Checked): that dir
// is a directory, and defines `app`, a Runtime of the std module Web.
func CheckApp(dir string) func(*dang.CheckedModule) error {
	return func(m *dang.CheckedModule) error {
		if err := checkDir(dir); err != nil {
			return err
		}
		return checkDefinesApp(dir, m)
	}
}

// checkDefinesApp checks that m, the module in dir, defines `app`, a Runtime.
func checkDefinesApp(dir string, m *dang.CheckedModule) error {
	err := m.CheckWebApp()
	if errors.Is(err, dang.ErrNoWebApp) {
		return fmt.Errorf("%s doesn't define app: a web app's module defines the Runtime to serve, e.g.\n\n\tlet app = start(App, init: Load)", dir)
	}
	return err
}

// errSendsGraphQL is a web app's code sending GraphQL itself.
var errSendsGraphQL = errors.New("a web app doesn't send GraphQL itself: it describes a query in a query block, which its host sends (Web's query and fetch)")

// checkSends checks that neither the app nor what it reaches of the modules it
// imports sends GraphQL itself. It would send it with the module's own client
// rather than the app's, and keep the visitor waiting for the response. On the
// web target the checker refuses such code first (a GraphQL expression is a
// query, and there is no GraphQL.run): this holds the server to refusing
// whatever the JS backend would.
func checkSends(m *dang.CheckedModule) error {
	var sends []string
	for _, loc := range m.GraphQLRuns() {
		sends = append(sends, fmt.Sprintf("%s:%d:%d: %s", loc.Filename, loc.Line, loc.Column, errSendsGraphQL))
	}
	if len(sends) == 0 {
		return nil
	}
	return errors.New(strings.Join(sends, "\n"))
}

func checkDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory: a web app is a directory module", dir)
	}
	return nil
}

// graphqlClients are the clients the app in dir's dang.toml configures (see
// dang.GraphQLClients), which send its operations, ops, or an error if they
// can't send them all (see checkClients).
func graphqlClients(ctx context.Context, dir string, ops []dang.GraphQLOperation) (map[string]graphql.Client, func(), error) {
	clients, stop, err := dang.GraphQLClients(ctx, dir)
	if err != nil {
		stop()
		return nil, nil, fmt.Errorf("resolving %s's imports: %w", dir, err)
	}
	if err := checkClients(dir, ops, clients); err != nil {
		stop()
		return nil, nil, err
	}
	return clients, stop, nil
}

// checkClients checks that the app in dir, whose dang.toml configures
// clients, configures every GraphQL import its modules query or mutate (ops):
// the host sends a native module's requests as it sends the app's own, with
// the app's client of that name, never the module's. An import nothing
// queries needs no client.
//
// Imports are matched by name, so two modules whose imports share one are
// both sent to the endpoint the app gives it, whatever each one's own
// dang.toml says.
func checkClients(dir string, ops []dang.GraphQLOperation, clients map[string]graphql.Client) error {
	path, config, err := dang.FindProjectConfig(dir)
	if err != nil {
		return err
	}
	toml := configName(dir, path)
	var missing []string
	for _, use := range usesOf(ops) {
		if _, ok := clients[use.imp]; ok {
			continue
		}
		var source *dang.ImportSource
		if config != nil {
			source = config.Imports[use.imp]
		}
		switch {
		case source == nil:
			missing = append(missing, fmt.Sprintf("%s, which %s doesn't declare: add [imports.%s] with the endpoint to use", use, toml, use.imp))
		case source.Path != "":
			missing = append(missing, fmt.Sprintf("%s, but in %s [imports.%s] is a Dang module (path): give one of the two another name, and declare the GraphQL import with the endpoint to use", use, toml, use.imp))
		default:
			missing = append(missing, fmt.Sprintf("%s, which %s declares without an endpoint: add the endpoint to use to [imports.%s]", use, toml, use.imp))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return errors.New(strings.Join(missing, "\n"))
}

// configName is how messages name the dang.toml at path, governing the app
// in dir, or the one to write if there is none.
func configName(dir, path string) string {
	own := filepath.Join(dir, "dang.toml")
	if abs, err := filepath.Abs(own); path == "" || err == nil && abs == path {
		return own
	}
	return path
}

// graphqlUse is a module's use of one of its GraphQL imports.
type graphqlUse struct {
	module, imp      string
	queries, mutates bool
}

// String says what the module does: "Users queries Test".
func (u graphqlUse) String() string {
	module := u.module
	if module == "" {
		module = "the app"
	}
	verb := "queries"
	switch {
	case u.queries && u.mutates:
		verb = "queries and mutates"
	case u.mutates:
		verb = "mutates"
	}
	return module + " " + verb + " " + u.imp
}

// usesOf is what ops use, by module and import, sorted, the app's first.
func usesOf(ops []dang.GraphQLOperation) []graphqlUse {
	var uses []graphqlUse
	for _, op := range ops {
		i := slices.IndexFunc(uses, func(u graphqlUse) bool { return u.module == op.Module && u.imp == op.Import })
		if i < 0 {
			i = len(uses)
			uses = append(uses, graphqlUse{module: op.Module, imp: op.Import})
		}
		if op.Mutation {
			uses[i].mutates = true
		} else {
			uses[i].queries = true
		}
	}
	slices.SortFunc(uses, func(a, b graphqlUse) int {
		if c := strings.Compare(a.module, b.module); c != 0 {
			return c
		}
		return strings.Compare(a.imp, b.imp)
	})
	return uses
}
