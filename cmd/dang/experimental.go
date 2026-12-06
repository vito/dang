package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/vito/dang/v2/pkg/dang"
)

// webTargetNotice is what the commands of the web target say first: it is
// experimental, and may change in any release.
const webTargetNotice = `note: the web target (target = "web", dang serve, dang build --target web) is experimental and may change in any release`

var webTargetNoticeOnce sync.Once

// noteWebTarget prints webTargetNotice to w, once per process.
func noteWebTarget(w io.Writer) {
	webTargetNoticeOnce.Do(func() {
		_, _ = fmt.Fprintln(w, webTargetNotice)
	})
}

// declaresWebTarget reports whether the dang.toml governing path, a script
// or a module's directory, declares `target = "web"`. A dang.toml that
// doesn't parse is reported by whatever reads it next.
func declaresWebTarget(path string) bool {
	dir := path
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		dir = filepath.Dir(path)
	}
	_, cfg, err := dang.FindProjectConfig(dir)
	return err == nil && cfg != nil && cfg.Target == dang.TargetWeb
}
