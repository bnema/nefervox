package gui

import (
	"strings"

	"bnema.dev/nefergui"

	"bnema.dev/nefervox/internal/domain"
)

// Report bubbles render a small Markdown subset: headings, lists, bold,
// code and links shown as text. Inline styles are color-only span classes
// defined in the overlay stylesheet.

type mdKind uint8

const (
	mdText mdKind = iota
	mdHeading1
	mdHeading2
	mdBullet
	mdNumbered
	mdBlank
)

// Inline span classes, colored by the overlay stylesheet.
const (
	mdStrong = "md-strong"
	mdCode   = "md-code"
	mdLink   = "md-link"
)

// mdBlock is one rendered report line. Spans hold sorted, non-overlapping
// byte offsets into text. Headings carry no spans: they render plain.
type mdBlock struct {
	kind  mdKind
	text  string
	spans []nefergui.Span
}

const mdBulletPrefix = "• "

// parseMarkdown splits a report into blocks. Tabs become spaces, then
// control and format runes other than line breaks are dropped. Runs of
// blank lines become one gap; leading and trailing gaps are dropped.
func parseMarkdown(src string) []mdBlock {
	src = strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if r != '\n' && domain.UnsafeTextRune(r) {
			return -1
		}
		return r
	}, src)
	var blocks []mdBlock
	for line := range strings.SplitSeq(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if len(blocks) != 0 && blocks[len(blocks)-1].kind != mdBlank {
				blocks = append(blocks, mdBlock{kind: mdBlank})
			}
			continue
		}
		blocks = append(blocks, parseBlock(trimmed))
	}
	if len(blocks) != 0 && blocks[len(blocks)-1].kind == mdBlank {
		blocks = blocks[:len(blocks)-1]
	}
	return blocks
}

// parseBlock classifies one non-blank line without surrounding spaces.
func parseBlock(line string) mdBlock {
	switch {
	case strings.HasPrefix(line, "# "):
		text, _ := parseInline(strings.TrimSpace(line[2:]))
		return mdBlock{kind: mdHeading1, text: text}
	case strings.HasPrefix(line, "## "):
		text, _ := parseInline(strings.TrimSpace(line[3:]))
		return mdBlock{kind: mdHeading2, text: text}
	case strings.HasPrefix(line, "- "), strings.HasPrefix(line, "* "):
		return prefixed(mdBullet, mdBulletPrefix, strings.TrimSpace(line[2:]))
	}
	if n := orderedMarker(line); n > 0 {
		return prefixed(mdNumbered, line[:n], strings.TrimSpace(line[n:]))
	}
	text, spans := parseInline(line)
	return mdBlock{kind: mdText, text: text, spans: spans}
}

// orderedMarker returns the length of a leading "N. " marker with its
// space, or 0 without one.
func orderedMarker(line string) int {
	i := 0
	for i < len(line) && i < 9 && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	if i == 0 || !strings.HasPrefix(line[i:], ". ") {
		return 0
	}
	return i + 2
}

func prefixed(kind mdKind, prefix, rest string) mdBlock {
	text, spans := parseInline(rest)
	for i := range spans {
		spans[i].Start += len(prefix)
		spans[i].End += len(prefix)
	}
	return mdBlock{kind: kind, text: prefix + text, spans: spans}
}

// parseInline removes **bold** and `code` markers and shows [label](url)
// as "label (url)". The spans cover the bold text, the code and the url, in
// byte offsets of the returned text. Unbalanced or empty markers stay as
// written.
func parseInline(line string) (string, []nefergui.Span) {
	var b strings.Builder
	var spans []nefergui.Span
	add := func(s, class string) {
		start := b.Len()
		b.WriteString(s)
		spans = append(spans, nefergui.Span{Start: start, End: b.Len(), Class: class})
	}
	for i := 0; i < len(line); {
		rest := line[i:]
		switch {
		case strings.HasPrefix(rest, "**"):
			if end := strings.Index(rest[2:], "**"); end > 0 {
				add(rest[2:2+end], mdStrong)
				i += 2 + end + 2
				continue
			}
			b.WriteString("**")
			i += 2
			continue
		case rest[0] == '`':
			if end := strings.IndexByte(rest[1:], '`'); end > 0 {
				add(rest[1:1+end], mdCode)
				i += 1 + end + 1
				continue
			}
		case rest[0] == '[':
			if label, url, n := link(rest); n > 0 {
				b.WriteString(label + " (")
				add(url, mdLink)
				b.WriteByte(')')
				i += n
				continue
			}
		}
		b.WriteByte(line[i])
		i++
	}
	return b.String(), spans
}

// link parses "[label](url)" at the start of s and returns its byte length,
// or 0 when s does not start with a link with a label and a url without
// spaces.
func link(s string) (label, url string, n int) {
	bracket := strings.IndexByte(s, ']')
	if bracket <= 1 || !strings.HasPrefix(s[bracket+1:], "(") {
		return "", "", 0
	}
	label = s[1:bracket]
	if strings.Contains(label, "[") {
		return "", "", 0
	}
	rest := s[bracket+2:]
	end := strings.IndexByte(rest, ')')
	if end <= 0 || strings.ContainsAny(rest[:end], " (") {
		return "", "", 0
	}
	return label, rest[:end], bracket + 2 + end + 1
}
