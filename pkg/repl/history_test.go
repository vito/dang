package repl

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHistoryAddKeepsAtMostMaxEntries(t *testing.T) {
	file := filepath.Join(t.TempDir(), "history")
	h := NewHistory(file)
	for i := range MaxHistoryEntries {
		h.Entries = append(h.Entries, fmt.Sprintf("entry-%d", i))
	}

	h.Add("newest")

	require.Len(t, h.Entries, MaxHistoryEntries)
	require.Equal(t, "entry-1", h.Entries[0], "the oldest entry is dropped")
	require.Equal(t, "newest", h.Entries[len(h.Entries)-1])

	data, err := os.ReadFile(file)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	require.Len(t, lines, MaxHistoryEntries, "the file is capped too, not only memory")
	require.Equal(t, "entry-1", lines[0])
	require.Equal(t, "newest", lines[len(lines)-1])
}

func TestHistoryLoadPreservesLeadingAndTrailingSpaces(t *testing.T) {
	file := filepath.Join(t.TempDir(), "history")
	require.NoError(t, os.WriteFile(file, []byte("  indented  \nsecond\r\n\n"), 0644))

	h := NewHistory(file)
	h.Load()

	require.Equal(t, []string{"  indented  ", "second"}, h.Entries)
}

func TestHistoryRoundTripPreservesEntryExactly(t *testing.T) {
	file := filepath.Join(t.TempDir(), "history")
	entry := "  first line\nsecond line  "

	NewHistory(file).Add(entry)

	h := NewHistory(file)
	h.Load()
	require.Equal(t, []string{entry}, h.Entries)
}
