package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
)

func Home(agent string) string {
	h, _ := os.UserHomeDir()
	switch agent {
	case "claude":
		return first(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(h, ".claude"))
	case "codex":
		return first(os.Getenv("CODEX_HOME"), filepath.Join(h, ".codex"))
	case "omp":
		return first(os.Getenv("THREAD_OMP_DIR"), os.Getenv("PI_CODING_AGENT_DIR"), filepath.Join(h, ".omp", "agent"))
	case "agy":
		return filepath.Join(h, ".gemini", "antigravity-cli")
	}
	return h
}
func ShortPath(p string) string {
	h := Home("")
	if h != "" && (p == h || strings.HasPrefix(p, h+"/")) {
		return "~" + p[len(h):]
	}
	return p
}
func expand(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		return Home("") + p[1:]
	}
	return p
}
func Rel(p, cwd string) string {
	if cwd != "" {
		if r, ok := strings.CutPrefix(p, strings.TrimRight(cwd, "/")+"/"); ok {
			return r
		}
	}
	return ShortPath(p)
}
func Mtime(p string) time.Time {
	if s, err := os.Stat(p); err == nil {
		return s.ModTime()
	}
	return time.Time{}
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
func str(x any) string            { v, _ := x.(string); return v }
func array(x any) []any           { v, _ := x.([]any); return v }
func object(x any) map[string]any { v, _ := x.(map[string]any); return v }
func number(x any) int {
	switch v := x.(type) {
	case float64:
		return int(v)
	case int64:
		return int(v)
	case int:
		return v
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}
func ParseTime(x any) time.Time {
	var n float64
	switch v := x.(type) {
	case string:
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05Z07:00", time.DateTime, "2006-01-02T15:04:05", "2006-01-02 15:04", time.DateOnly} {
			if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
				return t
			}
		}
		return time.Time{}
	case float64:
		n = v
	case int64:
		n = float64(v)
	case int:
		n = float64(v)
	default:
		return time.Time{}
	}
	if n > 1e11 {
		n /= 1000
	}
	return time.Unix(int64(n), int64((n-float64(int64(n)))*1e9))
}
func Ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd ago", d/(24*time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%dh ago", d/time.Hour)
	case d >= time.Minute:
		return fmt.Sprintf("%dm ago", d/time.Minute)
	}
	return "just now"
}
func FmtTime(t time.Time, relative bool) string {
	if t.IsZero() {
		return "?"
	}
	s := t.Local().Format("2006-01-02 15:04")
	if relative {
		s += " (" + Ago(t) + ")"
	}
	return s
}
func Clip1(s string, n int) string {
	if n <= 0 {
		return ""
	}
	var b strings.Builder
	space := false
	count := 0
	for _, r := range s {
		if unicode.Is(unicode.Co, r) {
			continue
		}
		if unicode.IsSpace(r) {
			space = count > 0
			continue
		}
		if space && count < n {
			b.WriteByte(' ')
			count++
			space = false
		}
		if count >= n {
			clean := b.String()
			_, size := utf8.DecodeLastRuneInString(clean)
			return clean[:len(clean)-size] + "…"
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

type compressed struct {
	*zstd.Decoder
	f *os.File
}

func (z compressed) Close() error { z.Decoder.Close(); return z.f.Close() }
func Open(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(path, ".zst") {
		return f, nil
	}
	z, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1))
	if err != nil {
		f.Close()
		return nil, err
	}
	return compressed{z, f}, nil
}

// Transcript lines can be larger than Scanner's token limit. Ignore partial JSON
// at the write frontier and OMP request snapshots, which repeat the full history.
func scanRows(r io.Reader, fn func(map[string]any)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadSlice('\n')
		skip := bytes.HasPrefix(line, []byte(`{"type":"api-request`))
		if err == bufio.ErrBufferFull {
			var joined []byte
			for {
				if !skip {
					joined = append(joined, line...)
				}
				if err != bufio.ErrBufferFull {
					break
				}
				line, err = br.ReadSlice('\n')
			}
			line = joined
		}
		if !skip && len(line) > 1 {
			var row map[string]any
			if json.Unmarshal(line, &row) == nil && row != nil {
				fn(row)
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
func EachRow(path string, fn func(map[string]any)) error {
	f, err := Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return scanRows(f, fn)
}
func Rows(path string) (rows []map[string]any, err error) {
	err = EachRow(path, func(r map[string]any) { rows = append(rows, r) })
	return
}
func HeadTail(path string) (head, tail []map[string]any) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return
	}
	size := info.Size()
	const end = 256 << 10
	if size <= end {
		scanRows(f, func(r map[string]any) { head = append(head, r) })
		return head, head
	}
	scanRows(io.LimitReader(f, 64<<10), func(r map[string]any) { head = append(head, r) })
	scanRows(io.NewSectionReader(f, size-end, end), func(r map[string]any) { tail = append(tail, r) })
	return
}
