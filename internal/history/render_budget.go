package history

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type readBlock struct {
	turn          int
	kind, text    string
	tool          *Item
	last, dropped bool
	clipped       bool // some of the call or its result is missing
	length        int
	original      string
	originalLen   int
}

type readBody struct {
	blocks  []readBlock
	calls   int // visible individual calls requested by --tools or --outputs
	protect int // first block of the newest selected turn
	size    int // visible runes, including a separator per block
	trimmed []string
}

func (body *readBody) add(turn int, kind, text string, tool *Item) {
	n := utf8.RuneCountInString(text)
	body.blocks = append(body.blocks, readBlock{turn: turn, kind: kind, text: text, length: n, tool: tool})
	body.size += n + 1
	if tool != nil {
		body.calls++
	}
}

func (body *readBody) replace(b *readBlock, text string) {
	n := utf8.RuneCountInString(text)
	body.size += n - b.length
	b.text, b.length = text, n
}

func (body *readBody) drop(b *readBlock) {
	body.size -= b.length + 1
	b.dropped = true
	if b.tool != nil {
		body.calls--
	}
}

func (body *readBody) marker(b *readBlock, text string) {
	body.size += b.length + 1
	b.dropped = false
	b.kind = "omitted"
	body.replace(b, text)
}

// clipNotice names the turns whose visible calls are incomplete, and the read
// that shows them whole.
func (body *readBody) clipNotice(id string) string {
	var turns []int
	calls := 0
	for n := range body.blocks {
		if b := &body.blocks[n]; b.clipped && !b.dropped {
			calls++
			if len(turns) == 0 || turns[len(turns)-1] != b.turn {
				turns = append(turns, b.turn)
			}
		}
	}
	if calls == 0 {
		return ""
	}
	span := renderSpan(turns)
	if len(span) > 24 {
		span = "N"
	}
	return fmt.Sprintf("[%s clipped; exact code and results: thread read %s --turns %s --full]", renderPlural(calls, "tool call"), id, span)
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

// Each step runs oldest first and stops as soon as the body fits. Always cut
// from the original message, not from a previous truncation marker.
func (body *readBody) fit(avail int) {
	old, latest := body.blocks[:body.protect], body.blocks[body.protect:]
	step := func(blocks []readBlock, kind string, last bool, limit int, label string) {
		for n := range blocks {
			if body.size <= avail {
				return
			}
			b := &blocks[n]
			if b.dropped || b.kind != kind || b.last != last {
				continue
			}
			if limit == 0 {
				body.drop(b)
			} else {
				if b.length <= limit+40 {
					continue
				}
				if b.originalLen == 0 {
					b.original, b.originalLen = b.text, b.length
				}
				keep := max(limit, b.length-(body.size-avail)-24)
				prefix := strings.TrimRightFunc(renderPrefix(b.original, keep), unicode.IsSpace)
				body.replace(b, prefix+fmt.Sprintf(" …[+%d chars]", b.originalLen-keep))
			}
			body.mark(label)
		}
	}
	step(body.blocks, "assistant", false, 200, "progress messages shortened")
	step(body.blocks, "note", false, 300, "notes shortened")
	if body.size > avail {
		body.thinNewest(latest, avail)
	}
	step(old, "tools", false, 0, "tool calls dropped")
	step(old, "assistant", false, 0, "progress messages dropped")
	step(old, "note", false, 0, "notes dropped")
	step(old, "assistant", true, 600, "older replies shortened")
	step(old, "flagged", false, 0, "failed or pending calls dropped")
	step(body.blocks, "user", false, 800, "user messages shortened")
	step(old, "assistant", true, 160, "older replies cut to a line")
	step(body.blocks, "user", false, 240, "user messages cut to a line")
	step(old, "assistant", true, 0, "older replies dropped")
	step(body.blocks, "user", false, 64, "older prompts shortened")
	if body.calls > 0 && body.size > avail {
		step(latest, "note", false, 0, "notes dropped")
		step(latest, "assistant", false, 0, "progress messages dropped")
		if body.size > avail {
			body.fitCalls(latest, avail)
		}
		return
	}
	if body.size > avail {
		body.omitOldTurns(avail)
	}
	step(latest, "tools", false, 0, "tool calls dropped")
	step(latest, "note", false, 0, "notes dropped")
	step(latest, "assistant", false, 0, "progress messages dropped")
	step(latest, "flagged", false, 0, "failed or pending calls dropped")
	step(latest, "user", false, 0, "earlier prompts dropped")
	if body.size > avail {
		body.fitExchange(latest, avail)
	}
}

// Explicit listings keep each call and its result together. Make room in
// the dialogue first, then remove individual calls from the oldest end.
func (body *readBody) fitCalls(latest []readBlock, avail int) {
	for n := range body.blocks {
		b := &body.blocks[n]
		if body.size <= avail {
			break
		}
		if !b.dropped && b.kind == "user" && !b.last {
			body.drop(b)
			body.mark("earlier prompts dropped")
		}
	}
	// A large final exchange must not crowd out the requested listing.
	exchange := 0
	for n := range latest {
		if b := &latest[n]; b.last {
			exchange += b.length + 1
		}
	}
	callBudget := avail - min(exchange, avail/2)
	var newest *readBlock
	for n := 0; n < len(body.blocks); {
		head := &body.blocks[n]
		n++
		empty := true
		for n < len(body.blocks) && body.blocks[n].turn == head.turn {
			b := &body.blocks[n]
			n++
			if b.dropped {
				continue
			}
			if b.tool != nil {
				if body.size-exchange > callBudget && body.calls > 1 {
					body.drop(b)
					continue
				}
				newest = b
			}
			empty = false
		}
		if empty && head.turn != latest[0].turn {
			body.drop(head)
		}
	}
	// Even a single clipped result can be large after indenting every line.
	if excess := body.size - exchange - callBudget; excess > 0 {
		body.replace(newest, renderClipMid(newest.text, max(0, newest.length-excess-32)))
		newest.clipped = true
	}
	if body.size > avail {
		body.fitExchange(latest, avail)
	}
}

func (body *readBody) omitOldTurns(avail int) {
	var omitted []int
	for n := 0; n < body.protect && body.size+100 > avail; {
		turn := body.blocks[n].turn
		omitted = append(omitted, turn)
		for n < body.protect && body.blocks[n].turn == turn {
			if !body.blocks[n].dropped {
				body.drop(&body.blocks[n])
			}
			n++
		}
	}
	if len(omitted) > 0 {
		span := renderSpan(omitted)
		body.mark("older turns omitted")
		body.marker(&body.blocks[0], fmt.Sprintf("[turns %s omitted to fit; read them with --turns %s]", span, span))
	}
}

// Keep both ends of a long autonomous turn's progress trail.
func (body *readBody) thinNewest(latest []readBlock, avail int) {
	progress := func(b *readBlock) bool {
		return !b.dropped && !b.last && (b.kind == "note" || b.kind == "assistant")
	}
	end, tail := len(latest), 0
	for end > 0 && tail < 8 {
		end--
		if progress(&latest[end]) {
			tail++
		}
	}
	var marker *readBlock
	seen := 0
	for n := range latest[:end] {
		b := &latest[n]
		if !progress(b) {
			continue
		}
		seen++
		if seen <= 2 {
			continue
		}
		if marker == nil {
			marker = b
		}
		body.drop(b)
		if body.size+100 <= avail {
			break
		}
	}
	if marker != nil {
		body.marker(marker, fmt.Sprintf("  [… %s skipped; find them with grep, or read with --turns %d --budget 0]", renderPlural(seen-2, "message"), latest[0].turn))
		body.mark("middle of latest turn skipped")
	}
}

// Split the available space between the latest prompt and reply,
// giving any unused share to the longer message and retaining both ends.
func (body *readBody) fitExchange(latest []readBlock, avail int) {
	var shorter, longer *readBlock
	for n := range latest {
		b := &latest[n]
		if !b.last {
			continue
		}
		if longer == nil || b.length > longer.length {
			shorter, longer = longer, b
		} else {
			shorter = b
		}
	}
	if longer == nil {
		return
	}
	cut := func(b *readBlock, space int) {
		// Leave room for renderClipMid's character count.
		body.replace(b, renderClipMid(b.text, max(0, space-32)))
		body.mark("latest messages cut in the middle")
	}
	if shorter != nil {
		half := (shorter.length + longer.length - (body.size - avail)) / 2
		if shorter.length > half {
			cut(shorter, half)
		}
	}
	if body.size > avail {
		cut(longer, longer.length-(body.size-avail))
	}
}
