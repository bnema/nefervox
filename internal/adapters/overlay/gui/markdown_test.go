package gui

import (
	"os"
	"testing"
	"time"

	"bnema.dev/nefergui"
	"bnema.dev/nefergui/neferguitest"
	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	clipboardmocks "bnema.dev/nefervox/internal/mocks/overlayclipboard"
)

func sp(start, end int, class string) nefergui.Span {
	return nefergui.Span{Start: start, End: end, Class: class}
}

func TestParseInline(t *testing.T) {
	for _, tc := range []struct {
		name, line, text string
		spans            []nefergui.Span
	}{
		{"plain", "Just text", "Just text", nil},
		{"bold", "a **b** c", "a b c", []nefergui.Span{sp(2, 3, mdStrong)}},
		{"code", "run `make check` now", "run make check now", []nefergui.Span{sp(4, 14, mdCode)}},
		{"link", "see [docs](https://x.dev/a) here", "see docs (https://x.dev/a) here", []nefergui.Span{sp(10, 25, mdLink)}},
		{"several", "**A** and `b` at [c](u)", "A and b at c (u)", []nefergui.Span{sp(0, 1, mdStrong), sp(6, 7, mdCode), sp(14, 15, mdLink)}},
		{"utf8 offsets", "é **ü界** `ç` [à](é)", "é ü界 ç à (é)", []nefergui.Span{sp(3, 8, mdStrong), sp(9, 11, mdCode), sp(16, 18, mdLink)}},
		{"unbalanced bold", "a **b c", "a **b c", nil},
		{"empty bold", "a **** b", "a **** b", nil},
		{"unbalanced code", "a `b c", "a `b c", nil},
		{"empty code", "a `` b", "a `` b", nil},
		{"link without url", "[a]() and [b] (c)", "[a]() and [b] (c)", nil},
		{"link with space in url", "[a](b c)", "[a](b c)", nil},
		{"link unclosed", "[a](b", "[a](b", nil},
		{"single star", "2 * 3 = 6", "2 * 3 = 6", nil},
		{"bold then unbalanced", "**a** **b", "a **b", []nefergui.Span{sp(0, 1, mdStrong)}},
		{"code inside bold stays literal", "**a `b`**", "a `b`", []nefergui.Span{sp(0, 5, mdStrong)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, spans := parseInline(tc.line)
			assert.Equal(t, tc.text, text)
			assert.Equal(t, tc.spans, spans)
			for i, s := range spans {
				assert.Less(t, s.Start, s.End)
				assert.LessOrEqual(t, s.End, len(text))
				if i > 0 {
					assert.LessOrEqual(t, spans[i-1].End, s.Start, "sorted, non-overlapping")
				}
			}
		})
	}
}

func TestParseMarkdown(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      []mdBlock
	}{
		{"heading 1", "# Title **x**", []mdBlock{{kind: mdHeading1, text: "Title x"}}},
		{"heading 2", "## Sub `c`", []mdBlock{{kind: mdHeading2, text: "Sub c"}}},
		{"heading needs space", "#tag", []mdBlock{{kind: mdText, text: "#tag"}}},
		{"heading 3 is text", "### Deep", []mdBlock{{kind: mdText, text: "### Deep"}}},
		{"dash item", "- one", []mdBlock{{kind: mdBullet, text: "• one"}}},
		{"star item", "* two", []mdBlock{{kind: mdBullet, text: "• two"}}},
		{"bold in item", "- a **b**", []mdBlock{{kind: mdBullet, text: "• a b", spans: []nefergui.Span{sp(6, 7, mdStrong)}}}},
		{"numbered", "12. twelve `x`", []mdBlock{{kind: mdNumbered, text: "12. twelve x", spans: []nefergui.Span{sp(11, 12, mdCode)}}}},
		{"number without space", "3.14 is pi", []mdBlock{{kind: mdText, text: "3.14 is pi"}}},
		{"indented item", "   - nested", []mdBlock{{kind: mdBullet, text: "• nested"}}},
		{"paragraph gaps", "\n\nA\n\n\n \nB\n\n", []mdBlock{{kind: mdText, text: "A"}, {kind: mdBlank}, {kind: mdText, text: "B"}}},
		{"controls dropped", "A\x00b\x1b\u200e\r\n- c\td\u202e", []mdBlock{{kind: mdText, text: "Ab"}, {kind: mdBullet, text: "• cd"}}},
		{"control inside markers", "**a\x07b**", []mdBlock{{kind: mdText, text: "ab", spans: []nefergui.Span{sp(0, 2, mdStrong)}}}},
		{"empty", " \n\t\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, parseMarkdown(tc.src))
		})
	}
}

func styledRenderer(t *testing.T) *nefergui.Renderer {
	t.Helper()
	f, err := openStylesheet()
	require.NoError(t, err)
	t.Cleanup(func() { f.close(zerowrap.Logger{}) })
	data, err := os.ReadFile(f.path)
	require.NoError(t, err)
	require.Equal(t, overlayCSS, string(data))
	for _, class := range []string{mdStrong, mdCode, mdLink} {
		require.Contains(t, overlayCSS, "span."+class+" {")
	}
	r, err := neferguitest.NewRenderer(nefergui.RendererConfig{Styles: f.path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func TestReportMarkdownView(t *testing.T) {
	r := styledRenderer(t)
	m := newModel(true)
	now := time.Now()
	raw := "# Results\n\n## Best pick\n- **Fast** option\n* `cheap` one\n1. see [site](https://example.com)\n\nPlain **unbalanced"
	m.set(domain.View{Phase: domain.PhaseDone, Report: true, Message: raw}, now)
	id := m.stack.reportID()
	require.NotZero(t, id)
	require.Len(t, m.stack.entries[0].blocks, 8)
	box := bubbleBox{460, 384}
	m.layout = stackLayout{boxes: map[uint64]bubbleBox{id: box}, icons: make(iconCache)}
	r.Resize(int(box.w), int(box.h)+2*stackGap, 1)
	var out nefergui.Output
	ok, err := r.Render(&out, m, func(f *nefergui.Frame, m *model) { m.layout.view(f, m, now.Add(bubbleIn), 1) })
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, r.HitWithin(float64(box.w)-26, stackGap+23, closeKey(id)))

	clipboard := clipboardmocks.NewMockClipboard(t)
	clipboard.EXPECT().SetClipboardText([]byte(raw)).Return(nil).Once()
	assert.True(t, m.stack.copy(id, clipboard, now, zerowrap.Logger{}), "copy sends the raw Markdown")
}

func TestOtherBubblesStayPlain(t *testing.T) {
	m := newModel(false)
	m.set(domain.View{Phase: domain.PhaseDone, Message: "**not** markdown"}, time.Now())
	require.Len(t, m.stack.entries, 1)
	assert.Nil(t, m.stack.entries[0].blocks)
	assert.Equal(t, "**not** markdown", m.stack.entries[0].message.text)
}
