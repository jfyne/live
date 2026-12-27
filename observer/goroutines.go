package observer

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
)

// GoroutineGroup summarizes goroutines sharing the same pprof stack trace.
type GoroutineGroup struct {
	ID       string
	Count    int
	TopFunc  string
	TopFile  string
	Category string
	Stack    string
}

// CollectGoroutines inspects runtime/pprof goroutine profiles and returns
// grouped stacks sorted by count descending, plus the total goroutine count.
func CollectGoroutines() ([]GoroutineGroup, int) {
	prof := pprof.Lookup("goroutine")
	if prof == nil {
		return nil, 0
	}
	var buf bytes.Buffer
	if err := prof.WriteTo(&buf, 1); err != nil {
		return nil, 0
	}
	return parseGoroutineProfile(buf.String())
}

func parseGoroutineProfile(raw string) ([]GoroutineGroup, int) {
	lines := strings.Split(raw, "\n")
	var groups []GoroutineGroup
	total := 0

	var curCount int
	var curLines []string
	flush := func() {
		if curCount <= 0 || len(curLines) == 0 {
			curCount = 0
			curLines = nil
			return
		}
		topFunc, topFile := extractTopFrame(curLines)
		stack := formatPprofStack(curLines)
		groups = append(groups, GoroutineGroup{
			ID:       hashStackID(curLines),
			Count:    curCount,
			TopFunc:  topFunc,
			TopFile:  topFile,
			Category: classifyGoroutine(topFunc, stack),
			Stack:    stack,
		})
		total += curCount
		curCount = 0
		curLines = nil
	}

	for _, line := range lines {
		if idx := strings.Index(line, " @ "); idx > 0 {
			if n, err := strconv.Atoi(strings.TrimSpace(line[:idx])); err == nil && n > 0 {
				flush()
				curCount = n
				continue
			}
		}
		if curCount > 0 && strings.HasPrefix(line, "#\t") {
			curLines = append(curLines, line)
		}
	}
	flush()

	slices.SortFunc(groups, func(a, b GoroutineGroup) int {
		if a.Count != b.Count {
			if a.Count > b.Count {
				return -1
			}
			return 1
		}
		return strings.Compare(a.TopFunc, b.TopFunc)
	})
	return groups, total
}

func parsePprofFrame(line string) (fn, file string, ok bool) {
	if !strings.HasPrefix(line, "#\t") {
		return "", "", false
	}
	raw := strings.Split(strings.TrimPrefix(line, "#"), "\t")
	cols := make([]string, 0, len(raw))
	for _, part := range raw {
		part = strings.TrimSpace(part)
		if part != "" {
			cols = append(cols, part)
		}
	}
	if len(cols) >= 2 && strings.HasPrefix(cols[0], "0x") {
		fn = cols[1]
		if len(cols) >= 3 {
			file = cols[2]
		}
	} else if len(cols) >= 1 {
		fn = cols[0]
		if len(cols) >= 2 {
			file = cols[1]
		}
	}
	if idx := strings.LastIndex(fn, "+0x"); idx > 0 {
		fn = fn[:idx]
	}
	if fn == "" {
		return "", "", false
	}
	return fn, file, true
}

func shortLocation(file string) string {
	norm := strings.ReplaceAll(file, "\\", "/")
	parts := strings.Split(norm, "/")
	if len(parts) > 2 {
		return parts[len(parts)-2] + "/" + parts[len(parts)-1]
	}
	return norm
}

func formatPprofStack(frames []string) string {
	out := make([]string, 0, len(frames))
	for _, f := range frames {
		fn, file, ok := parsePprofFrame(f)
		if !ok {
			out = append(out, strings.TrimSpace(f))
			continue
		}
		if file != "" {
			out = append(out, fn+"\n    "+file)
		} else {
			out = append(out, fn)
		}
	}
	return strings.Join(out, "\n")
}

func extractTopFrame(frames []string) (topFunc, topFile string) {
	for _, f := range frames {
		fn, file, ok := parsePprofFrame(f)
		if !ok {
			continue
		}
		if topFunc == "" {
			topFunc = fn
			topFile = shortLocation(file)
		}
		// Prefer the first frame outside runtime/sync/syscall internals for readability.
		if !strings.HasPrefix(fn, "runtime.") && !strings.HasPrefix(fn, "sync.") && !strings.HasPrefix(fn, "internal/") && !strings.HasPrefix(fn, "syscall.") {
			return fn, shortLocation(file)
		}
	}
	if topFunc == "" {
		return "unknown", ""
	}
	return topFunc, topFile
}

func hashStackID(frames []string) string {
	h := fnv.New32a()
	for _, f := range frames {
		if fn, file, ok := parsePprofFrame(f); ok {
			_, _ = h.Write([]byte(fn))
			_, _ = h.Write([]byte{'|'})
			_, _ = h.Write([]byte(file))
			_, _ = h.Write([]byte{'\n'})
		} else {
			_, _ = h.Write([]byte(f))
		}
	}
	return fmt.Sprintf("%08x", h.Sum32())
}

func classifyGoroutine(topFunc, stack string) string {
	switch {
	case strings.Contains(stack, "github.com/jfyne/live"):
		return "live"
	case strings.Contains(stack, "net/http"):
		return "net/http"
	case strings.HasPrefix(topFunc, "runtime.") || strings.HasPrefix(topFunc, "internal/"):
		return "runtime"
	default:
		return "other"
	}
}
