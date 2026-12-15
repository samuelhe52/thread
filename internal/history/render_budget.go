package history

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type readBlock struct {
	turn                     int
	kind, text               string
	tools                    []*Item
	last, dropped, collapsed bool
	length                   int
	original                 string
	originalLen, cut         int
	messages, calls          int // counts on a skipped-middle marker
}

type readBody struct {
	cwd     string
	blocks  []readBlock
	protect int // first block of the newest two selected turns
	size    int // visible runes, including a separator per block
	trimmed []string
}

func (body *readBody) add(turn int, kind, text string, tools []*Item) {
	n := utf8.RuneCountInString(text)
	body.blocks = append(body.blocks, readBlock{turn: turn, kind: kind, text: text, length: n, tools: tools})
	body.size += n + 1
}

func (body *readBody) replace(b *readBlock, text string) {
	n := utf8.RuneCountInString(text)
	body.size += n - b.length
	b.text, b.length = text, n
}

func (body *readBody) drop(b *readBlock) {
	body.size -= b.length + 1
	b.dropped = true
}

func (body *readBody) marker(b *readBlock, text string) {
	if b.dropped {
		body.size += b.length + 1
		b.dropped = false
	}
	b.kind = "omitted"
	body.replace(b, text)
}

func (body *readBody) writeTo(out *strings.Builder) {
	first := true
	for n := range body.blocks {
		b := &body.blocks[n]
		if !b.dropped {
			if !first {
				out.WriteByte('\n')
			}
			out.WriteString(b.text)
			first = false
		}
	}
}

// Each step runs oldest first and stops as soon as the body fits. A zero limit
// drops the matching block; a positive limit cuts from its original text, so a
// later step won't shorten the truncation marker or count it as omitted content.
func (body *readBody) fit(avail int) {
	if body.size <= avail {
		return
	}
	old := body.blocks[:body.protect]
	step := func(blocks []readBlock, kind string, last bool, limit int, label string) {
		for n := range blocks {
			if body.size <= avail {
				return
			}
			b := &blocks[n]
			if b.dropped || b.kind != kind || b.last != last {
				continue
			}
			switch {
			case limit == 0:
				body.drop(b)
			case kind == "tools":
				if b.collapsed {
					continue
				}
				body.replace(b, renderToolSummary(b.tools, body.cwd))
				b.collapsed = true
			default:
				if b.cut == 0 {
					b.original, b.originalLen = b.text, b.length
				}
				if b.originalLen <= limit+40 || b.cut != 0 && b.cut <= limit {
					continue
				}
				prefix := strings.TrimRightFunc(renderPrefix(b.original, limit), unicode.IsSpace)
				body.replace(b, prefix+fmt.Sprintf(" …[+%d chars]", b.originalLen-limit))
				b.cut = limit
			}
			body.mark(label)
		}
	}
	step(old, "tools", false, 1, "tool calls summarized")
	step(old, "assistant", false, 200, "intermediate assistant messages shortened")
	step(old, "assistant", true, 600, "final replies shortened")
	step(old, "user", false, 800, "user messages shortened")
	step(old, "tools", false, 0, "tool summaries dropped")
	step(old, "assistant", false, 0, "intermediate assistant messages dropped")
	step(old, "note", false, 0, "notes dropped")
	step(old, "assistant", true, 160, "final replies cut to a line")
	step(old, "user", false, 240, "user messages cut to a line")
	step(body.blocks, "tools", false, 1, "tool calls summarized")
	step(old, "assistant", true, 0, "old replies dropped")
	step(old, "user", false, 120, "old prompts cut to 120 chars")
	if body.size > avail {
		body.omitOldTurns(avail)
	}
	step(body.blocks, "assistant", false, 300, "intermediate assistant messages shortened")
	step(body.blocks, "note", false, 300, "notes shortened")
	if body.size > avail {
		body.thinNewest(avail)
	}
	if body.size > avail {
		body.cutLongest(avail)
	}
}

func (body *readBody) omitOldTurns(avail int) {
	var omitted []int
	var marker *readBlock
	for n := 0; n < body.protect && body.size > avail; {
		start := n
		turn := body.blocks[start].turn
		for n < body.protect && body.blocks[n].turn == turn {
			n++
		}
		if body.blocks[start].dropped || body.blocks[start].kind == "omitted" {
			continue
		}
		if marker == nil {
			marker = &body.blocks[start]
		}
		omitted = append(omitted, turn)
		for j := start; j < n; j++ {
			if !body.blocks[j].dropped {
				body.drop(&body.blocks[j])
			}
		}
	}
	if marker != nil {
		span := renderSpan(omitted)
		body.mark("turns " + span + " omitted")
		body.marker(marker, fmt.Sprintf("[turns %s omitted to fit; read them with --turns %s]", span, span))
	}
}

// Thin a single long autonomous turn without losing either end of its progress
// trail, any prompt (including steering), or its last assistant reply.
func (body *readBody) thinNewest(avail int) {
	var thinned []int
	for n := body.protect; n < len(body.blocks) && body.size > avail; {
		turn := body.blocks[n].turn
		var mids []*readBlock
		var marker *readBlock
		for n < len(body.blocks) && body.blocks[n].turn == turn {
			b := &body.blocks[n]
			n++
			if b.dropped || b.last {
				continue
			}
			switch b.kind {
			case "omitted":
				marker = b
			case "tools", "note", "assistant":
				mids = append(mids, b)
			}
		}
		if len(mids) <= 10 {
			continue
		}
		if marker == nil {
			marker = mids[2]
		}
		for _, b := range mids[2 : len(mids)-8] {
			body.drop(b)
			if b.kind == "assistant" {
				marker.messages++
			}
			marker.calls += len(b.tools)
			if body.size <= avail {
				break
			}
		}
		var parts []string
		if marker.messages > 0 {
			parts = append(parts, renderPlural(marker.messages, "progress message"))
		}
		if marker.calls > 0 {
			parts = append(parts, renderPlural(marker.calls, "tool call"))
		}
		if len(parts) == 0 {
			parts = append(parts, "notes")
		}
		body.marker(marker, fmt.Sprintf("  [… %s skipped; find them with grep, or read them with --turns %d --budget 60000]", strings.Join(parts, " and "), turn))
		thinned = append(thinned, turn)
	}
	if len(thinned) != 0 {
		label := "turn"
		if len(thinned) > 1 {
			label = "turns"
		}
		body.mark("the middle of " + label + " " + renderSpan(thinned) + " skipped")
	}
}

func (b *readBlock) cutRank() int {
	switch b.kind {
	case "tools":
		return 0
	case "note":
		return 1
	case "assistant":
		if b.last {
			return 3
		}
		return 2
	case "user":
		return 4
	}
	return -1
}

func (body *readBody) cutLongest(avail int) {
	var candidates []*readBlock
	for n := range body.blocks {
		b := &body.blocks[n]
		if !b.dropped && b.length > 500 && b.cutRank() >= 0 {
			candidates = append(candidates, b)
		}
	}
	slices.SortStableFunc(candidates, func(a, b *readBlock) int {
		if rank := a.cutRank() - b.cutRank(); rank != 0 {
			return rank
		}
		return b.length - a.length
	})
	for _, b := range candidates {
		if body.size <= avail {
			break
		}
		keep := max(400, b.length-(body.size-avail)-100)
		body.replace(b, renderClipMid(b.text, keep))
		body.mark("long blocks in the newest turns cut in the middle")
	}
}
