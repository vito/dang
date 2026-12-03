// Command serve serves a fake GitHub GraphQL API (see fakegithub), to run
// the dashboard (demos/ghdash) on without a token, as its end-to-end test
// does (demos/live/testdata/e2e.js):
//
//	go run ./demos/live/fakegithub/serve &
//	GITHUB_GRAPHQL_URL=http://localhost:8081/graphql GITHUB_TOKEN=fake-token \
//	  go run ./demos/live -js demos/ghdash
//
// Run it from the repository's root, or point -schema at GitHub's schema.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"

	"github.com/vito/dang/v2/demos/live/fakegithub"
)

func main() {
	addr := flag.String("addr", "localhost:8081", "address to listen on")
	schema := flag.String("schema", "demos/ghdash/github.graphqls", "GitHub's GraphQL schema")
	fail := flag.String("fail", "", "fail the searches whose query contains this")
	flag.Parse()
	sdl, err := os.ReadFile(*schema)
	if err != nil {
		log.Fatal(err)
	}
	f, err := fakegithub.New(string(sdl))
	if err != nil {
		log.Fatal(err)
	}
	f.Fail = *fail
	log.Printf("serving GitHub's GraphQL API on http://%s/graphql (token %q)", *addr, fakegithub.Token)
	log.Fatal(http.ListenAndServe(*addr, f))
}
