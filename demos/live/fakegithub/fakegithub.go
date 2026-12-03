// Package fakegithub answers GitHub's GraphQL API from canned data
// (github.json), enough for the dashboard (demos/ghdash) to run without a
// network or a token: demos/live's tests run it on one, and so can a person
// (see the serve command beside it).
//
// It checks each query against GitHub's schema (demos/ghdash/github.graphqls)
// and answers it by walking its selections over the data, as GitHub would.
// The data's PRs are what search finds: `is:open` or `is:merged` ones, in
// `repo:owner/name` and `merged:>=YYYY-MM-DD` if the query says, in the
// data's order, paged by first and after. Everything below a PR is as the
// dashboard's query selects it (labels(first: 6) and the like ignore their
// arguments): a field the data leaves out is null, an error if the schema
// says it can't be. The data is of a dashboard viewed at
// 2026-12-03T10:00:00Z.
package fakegithub

import (
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

//go:embed github.json
var githubJSON []byte

// Token is the token the fake wants, sent as GitHub wants it:
// `Authorization: Bearer <token>`.
const Token = "fake-token"

// Server is a fake GitHub GraphQL endpoint.
type Server struct {
	// Fail is a search that fails, with a GraphQL error, when its query
	// contains it.
	Fail string

	schema *ast.Schema
	data   struct {
		Viewer       map[string]any   `json:"viewer"`
		PullRequests []map[string]any `json:"pullRequests"`
	}
}

// New makes a fake answering queries of the schema in sdl, GitHub's.
func New(sdl string) (*Server, error) {
	schema, err := gqlparser.LoadSchema(&ast.Source{Name: "github.graphqls", Input: sdl})
	if err != nil {
		return nil, err
	}
	f := &Server{schema: schema}
	if err := json.Unmarshal(githubJSON, &f.data); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+Token {
		http.Error(w, "Bad credentials", http.StatusUnauthorized)
		return
	}
	var req struct {
		Query         string         `json:"query"`
		Variables     map[string]any `json:"variables"`
		// A pointer, to tell an absent operationName from "": GitHub
		// picks the only operation for the first and refuses the second.
		OperationName *string `json:"operationName"`
	}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var res struct {
		Data   any           `json:"data"`
		Errors gqlerror.List `json:"errors,omitempty"`
	}
	opName := ""
	if req.OperationName != nil {
		opName = *req.OperationName
	}
	doc, errs := gqlparser.LoadQuery(f.schema, req.Query)
	if len(errs) > 0 {
		res.Errors = errs
	} else if req.OperationName != nil && opName == "" {
		res.Errors = gqlerror.List{gqlerror.Errorf(`No operation named ""`)}
	} else if op := doc.Operations.ForName(opName); op == nil {
		res.Errors = gqlerror.List{gqlerror.Errorf("No operation named %q", opName)}
	} else if data, err := f.selectSet(op.SelectionSet, nil, "Query", req.Variables); err != nil {
		res.Errors = gqlerror.List{gqlerror.Errorf("%s", err)}
	} else {
		res.Data = data
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

// selectSet answers set on obj, an object of the type named typeName (the
// root, Query, if obj is nil).
func (f *Server) selectSet(set ast.SelectionSet, obj map[string]any, typeName string, vars map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for _, sel := range set {
		var frag ast.SelectionSet
		var cond string
		switch s := sel.(type) {
		case *ast.Field:
			if s.Name == "__typename" {
				out[s.Alias] = typeName
				continue
			}
			var raw any
			if obj == nil {
				switch s.Name {
				case "viewer":
					raw = f.data.Viewer
				case "search":
					var err error
					if raw, err = f.search(s.ArgumentMap(vars)); err != nil {
						return nil, err
					}
				default:
					return nil, fmt.Errorf("the fake has no Query.%s", s.Name)
				}
			} else {
				raw = obj[s.Name]
			}
			v, err := f.complete(s.Definition.Type, s.SelectionSet, raw, vars)
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", typeName, s.Name, err)
			}
			out[s.Alias] = v
			continue
		case *ast.InlineFragment:
			frag, cond = s.SelectionSet, s.TypeCondition
		case *ast.FragmentSpread:
			frag, cond = s.Definition.SelectionSet, s.Definition.TypeCondition
		}
		if cond != "" && cond != typeName && !slices.ContainsFunc(f.schema.GetPossibleTypes(f.schema.Types[cond]), func(d *ast.Definition) bool {
			return d.Name == typeName
		}) {
			continue
		}
		more, err := f.selectSet(frag, obj, typeName, vars)
		if err != nil {
			return nil, err
		}
		for k, v := range more {
			out[k] = v
		}
	}
	return out, nil
}

// complete answers a field of type t, its data raw, with its selections.
func (f *Server) complete(t *ast.Type, set ast.SelectionSet, raw any, vars map[string]any) (any, error) {
	if raw == nil {
		if t.NonNull {
			return nil, fmt.Errorf("the data has null for %s", t)
		}
		return nil, nil
	}
	if t.Elem != nil {
		elems, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("the data has %T for %s", raw, t)
		}
		out := make([]any, len(elems))
		for i, e := range elems {
			v, err := f.complete(t.Elem, set, e, vars)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = v
		}
		return out, nil
	}
	if len(set) == 0 {
		return raw, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the data has %T for %s", raw, t)
	}
	// An interface's or a union's data names its type.
	typeName := t.Name()
	if name, ok := obj["__typename"].(string); ok {
		typeName = name
	} else if f.schema.Types[typeName].Kind != ast.Object {
		return nil, fmt.Errorf("the data has no __typename for %s", t)
	}
	return f.selectSet(set, obj, typeName, vars)
}

// search finds the data's PRs for a search's arguments.
func (f *Server) search(args map[string]any) (any, error) {
	query, _ := args["query"].(string)
	if f.Fail != "" && strings.Contains(query, f.Fail) {
		return nil, fmt.Errorf("Something went wrong while executing your query.")
	}
	var state, repo, mergedSince string
	for _, q := range strings.Fields(query) {
		switch {
		case q == "is:open":
			state = "OPEN"
		case q == "is:merged":
			state = "MERGED"
		case strings.HasPrefix(q, "repo:"):
			repo = strings.TrimPrefix(q, "repo:")
		case strings.HasPrefix(q, "merged:>="):
			mergedSince = strings.TrimPrefix(q, "merged:>=")
		}
	}
	var found []any
	for _, pr := range f.data.PullRequests {
		if state != "" && pr["state"] != state {
			continue
		}
		if repo != "" {
			r, _ := pr["repository"].(map[string]any)
			if r == nil || r["nameWithOwner"] != repo {
				continue
			}
		}
		// RFC 3339 times sort as text, after the date they start with.
		if at, _ := pr["mergedAt"].(string); mergedSince != "" && at < mergedSince {
			continue
		}
		node := map[string]any{"__typename": "PullRequest"}
		for k, v := range pr {
			node[k] = v
		}
		found = append(found, node)
	}
	first, err := intArg(args["first"])
	if err != nil {
		return nil, err
	}
	offset := 0
	if after, ok := args["after"].(string); ok {
		n, err := base64.StdEncoding.DecodeString(after)
		if err != nil {
			return nil, err
		}
		if offset, err = strconv.Atoi(strings.TrimPrefix(string(n), "cursor:")); err != nil {
			return nil, err
		}
	}
	offset = min(offset, len(found))
	end := min(offset+first, len(found))
	return map[string]any{
		"issueCount": len(found),
		"pageInfo": map[string]any{
			"hasNextPage": end < len(found),
			"endCursor":   base64.StdEncoding.EncodeToString([]byte("cursor:" + strconv.Itoa(end))),
		},
		"nodes": found[offset:end],
	}, nil
}

// intArg reads an Int argument, given as a literal or a variable.
func intArg(v any) (int, error) {
	switch n := v.(type) {
	case int64:
		return int(n), nil
	case json.Number:
		i, err := n.Int64()
		return int(i), err
	case float64:
		return int(n), nil
	}
	return 0, fmt.Errorf("expected an Int, got %T", v)
}
