// Command wasmsize attributes a Go-built WebAssembly module's code to Go
// packages, using the function names in its "name" section, and reports the
// data section and the largest functions. Research tool: run it on a
// playground build (GOOS=js GOARCH=wasm go build ./cmd/dang-playground).
//
//	go run ./research/perf/wasmsize dang.wasm
package main

import (
	"bufio"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: wasmsize <module.wasm>")
		os.Exit(2)
	}
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(data) < 8 || string(data[:4]) != "\x00asm" {
		fmt.Fprintln(os.Stderr, "not a wasm module")
		os.Exit(1)
	}

	var (
		imported  int
		bodySizes []int
		names     = map[int]string{}
		sections  = map[string]int{}
	)
	r := &reader{b: data, i: 8}
	for r.i < len(r.b) {
		id := r.byte()
		size := int(r.uleb())
		end := r.i + size
		switch id {
		case 0:
			name := r.name()
			sections["custom "+name] += size
			if name == "name" {
				for r.i < end {
					sub := r.byte()
					subSize := int(r.uleb())
					subEnd := r.i + subSize
					if sub == 1 {
						for n := int(r.uleb()); n > 0; n-- {
							idx := int(r.uleb())
							names[idx] = r.name()
						}
					}
					r.i = subEnd
				}
			}
		case 2:
			sections["import"] += size
			for n := int(r.uleb()); n > 0; n-- {
				r.name()
				r.name()
				switch r.byte() {
				case 0:
					r.uleb()
					imported++
				case 1:
					r.byte()
					r.limits()
				case 2:
					r.limits()
				case 3:
					r.byte()
					r.byte()
				}
			}
		case 10:
			sections["code"] += size
			for n := int(r.uleb()); n > 0; n-- {
				bodySize := int(r.uleb())
				bodySizes = append(bodySizes, bodySize)
				r.i += bodySize
			}
		case 11:
			sections["data"] += size
		default:
			sections[fmt.Sprintf("section %d", id)] += size
		}
		r.i = end
	}

	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()
	fmt.Fprintf(out, "total %d bytes\n\nsections:\n", len(data))
	printSorted(out, sections, 0)

	byPkg := map[string]int{}
	type fn struct {
		name string
		size int
	}
	var fns []fn
	for i, size := range bodySizes {
		name := names[imported+i]
		byPkg[packageOf(name)] += size
		fns = append(fns, fn{name, size})
	}
	fmt.Fprintf(out, "\ncode by package (top 40 of %d):\n", len(byPkg))
	printSorted(out, byPkg, 40)

	byModule := map[string]int{}
	for pkg, size := range byPkg {
		byModule[moduleOf(pkg)] += size
	}
	fmt.Fprintf(out, "\ncode by module:\n")
	printSorted(out, byModule, 30)

	sort.Slice(fns, func(i, j int) bool { return fns[i].size > fns[j].size })
	fmt.Fprintf(out, "\nlargest functions:\n")
	for _, f := range fns[:min(15, len(fns))] {
		fmt.Fprintf(out, "%10d  %s\n", f.size, f.name)
	}
}

func printSorted(out *bufio.Writer, sizes map[string]int, limit int) {
	keys := make([]string, 0, len(sizes))
	for k := range sizes {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return sizes[keys[i]] > sizes[keys[j]] })
	if limit > 0 && len(keys) > limit {
		keys = keys[:limit]
	}
	for _, k := range keys {
		fmt.Fprintf(out, "%10d  %s\n", sizes[k], k)
	}
}

// domainPrefix matches the host of a non-standard import path as the wasm
// name section spells it, with "/" written as "_": "github.com_vito_...".
var domainPrefix = regexp.MustCompile(`^[a-z0-9-]+\.(com|org|in|io|net|dev)_`)

// packageOf returns the import path of a Go symbol name in a wasm name
// section, such as "github.com_vito_dang_v2_pkg_dang.registerStdlib" or
// "net_http.(*Transport).dialConn", with "/" restored for "_" (lossily: a
// path element with "_" of its own is split too).
func packageOf(name string) string {
	if name == "" {
		return "<unnamed>"
	}
	start := 0
	if m := domainPrefix.FindString(name); m != "" {
		start = len(m)
	}
	dot := strings.Index(name[start:], ".")
	if dot < 0 {
		return name
	}
	return strings.ReplaceAll(name[:start+dot], "_", "/")
}

// moduleOf groups a package path: the standard library by its top-level
// package, this repository by its first two directories, and other modules
// by their first three path elements.
func moduleOf(pkg string) string {
	parts := strings.Split(pkg, "/")
	if !strings.Contains(parts[0], ".") {
		return "std:" + parts[0]
	}
	n := 3
	if strings.HasPrefix(pkg, "github.com/vito/dang/v2/") {
		n = 6
	}
	if len(parts) > n {
		parts = parts[:n]
	}
	return strings.Join(parts, "/")
}

type reader struct {
	b []byte
	i int
}

func (r *reader) byte() byte {
	b := r.b[r.i]
	r.i++
	return b
}

func (r *reader) uleb() uint64 {
	var v uint64
	var shift uint
	for {
		b := r.byte()
		v |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return v
		}
		shift += 7
	}
}

func (r *reader) name() string {
	n := int(r.uleb())
	s := string(r.b[r.i : r.i+n])
	r.i += n
	return s
}

func (r *reader) limits() {
	if r.byte()&1 != 0 {
		r.uleb()
		r.uleb()
		return
	}
	r.uleb()
}
