package dang

// What recording the reach graph on every inference costs a program with no
// `live`. Not part of the suite: bench.sh copies this file into pkg/dang of
// two checkouts (before and after the live check) and compares.
//
// Both benchmarks infer as CompileJS and an editor do, with no check asking
// for the graph: before the change nothing was recorded on this path, so
// this is the most the change can cost. (The interpreter already recorded
// calls for @js(only: true), so it pays less.) Parsing is left out of the
// time.

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/vito/dang/v2/pkg/hm"
)

// REACH_BENCH_FILE is a script; REACH_BENCH_DIR a directory module.
func BenchmarkReachInferFile(b *testing.B) {
	path := os.Getenv("REACH_BENCH_FILE")
	if path == "" {
		b.Skip("REACH_BENCH_FILE is not set")
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		ctx, err := ensureProjectImports(context.Background(), filepath.Dir(path))
		if err != nil {
			b.Fatal(err)
		}
		version, err := VersionForDir(ctx, filepath.Dir(path))
		if err != nil {
			b.Fatal(err)
		}
		ctx = bindContextVersion(ctx, filepath.Dir(path))
		parsed, err := ParseFileWithRecovery(path, GlobalStore("filePath", path), WithVersion(version))
		if err != nil {
			b.Fatal(err)
		}
		node := parsed.(*FileBlock)
		node.Forms = InjectAutoImports(ctx, node.Forms)
		ctx = withModuleScope(ctx, &moduleScope{label: "file:" + path})
		scope := NewPreludeTypeScope("")
		b.StartTimer()
		if _, err := Infer(ctx, scope, node, true); err != nil {
			b.Fatal(ConvertInferError(err))
		}
	}
}

// BenchmarkReachInferDirFocused infers REACH_BENCH_DIR as an editor does
// with one file open, which infers the other files' declarations only. An
// editor now infers a module defining `live` in full instead
// (BenchmarkReachInferDir on the same directory): the two say what that
// costs per analysis.
func BenchmarkReachInferDirFocused(b *testing.B) {
	dir := os.Getenv("REACH_BENCH_DIR")
	if dir == "" {
		b.Skip("REACH_BENCH_DIR is not set")
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		ctx, blocks, err := parseDirBlocks(context.Background(), dir)
		if err != nil {
			b.Fatal(err)
		}
		ctx = withModuleScope(ctx, &moduleScope{label: "dir:" + dir})
		scope := NewPreludeTypeScope("")
		b.StartTimer()
		if err := InferDirectoryFilesFocused(ctx, blocks, blocks[0], scope, hm.NewSimpleFresher()); err != nil {
			b.Fatal(ConvertInferError(err))
		}
	}
}

func BenchmarkReachInferDir(b *testing.B) {
	dir := os.Getenv("REACH_BENCH_DIR")
	if dir == "" {
		b.Skip("REACH_BENCH_DIR is not set")
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		ctx, blocks, err := parseDirBlocks(context.Background(), dir)
		if err != nil {
			b.Fatal(err)
		}
		ctx = withModuleScope(ctx, &moduleScope{label: "dir:" + dir})
		scope := NewPreludeTypeScope("")
		b.StartTimer()
		if err := InferDirectoryFiles(ctx, blocks, scope, hm.NewSimpleFresher()); err != nil {
			b.Fatal(ConvertInferError(err))
		}
	}
}
