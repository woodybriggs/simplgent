package main

import (
	"strings"
	"sync"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
)

func sp(s string) *string { return &s }
func bp(b bool) *bool     { return &b }
func up(u uint) *uint     { return &u }

// mdStyle is glamour's dark theme re-skinned with the TUI palette, with the
// document margins removed so output sits flush against the message bar.
var mdStyle = func() ansi.StyleConfig {
	s := styles.DarkStyleConfig

	s.Document = ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Color: sp(colText)}}
	s.Paragraph = ansi.StyleBlock{}
	s.Text = ansi.StylePrimitive{}

	s.BlockQuote = ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{Color: sp(colDim), Italic: bp(true)},
		Indent:         up(1),
		IndentToken:    sp("▎ "),
	}

	s.Heading = ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{
		BlockSuffix: "\n", Color: sp(colAccent2), Bold: bp(true),
	}}
	s.H1 = ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{
		Prefix: " ", Suffix: " ", Color: sp("#14121F"), BackgroundColor: sp(colAccent), Bold: bp(true),
	}}
	s.H2 = ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Prefix: "▌ ", Color: sp(colAccent2)}}
	s.H3 = ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Prefix: "▸ ", Color: sp(colPink)}}
	s.H4 = ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Prefix: "› ", Color: sp(colAmber)}}
	s.H5 = ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Prefix: "› ", Color: sp(colText)}}
	s.H6 = ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Prefix: "› ", Color: sp(colDim), Bold: bp(false)}}

	s.Strong = ansi.StylePrimitive{Bold: bp(true), Color: sp("#FFFFFF")}
	s.Emph = ansi.StylePrimitive{Italic: bp(true)}
	s.Strikethrough = ansi.StylePrimitive{CrossedOut: bp(true), Color: sp(colDim)}
	s.HorizontalRule = ansi.StylePrimitive{Color: sp(colFaint), Format: "\n────────────────\n"}

	s.Item = ansi.StylePrimitive{BlockPrefix: "• "}
	s.Enumeration = ansi.StylePrimitive{BlockPrefix: ". ", Color: sp(colAccent2)}
	s.Task = ansi.StyleTask{Ticked: "✓ ", Unticked: "☐ "}

	s.Link = ansi.StylePrimitive{Color: sp(colDim), Underline: bp(true)}
	s.LinkText = ansi.StylePrimitive{Color: sp(colAccent2), Bold: bp(true)}
	s.Image = ansi.StylePrimitive{Color: sp(colDim), Underline: bp(true)}
	s.ImageText = ansi.StylePrimitive{Color: sp(colPink), Format: "🖼 {{.text}} →"}

	s.Code = ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{
		Prefix: " ", Suffix: " ", Color: sp(colCode), BackgroundColor: sp("#24223A"),
	}}

	chroma := *styles.DarkStyleConfig.CodeBlock.Chroma
	chroma.Text = ansi.StylePrimitive{Color: sp(colText)}
	chroma.Comment = ansi.StylePrimitive{Color: sp(colDim), Italic: bp(true)}
	chroma.Keyword = ansi.StylePrimitive{Color: sp(colAccent)}
	chroma.KeywordReserved = ansi.StylePrimitive{Color: sp(colPink)}
	chroma.KeywordNamespace = ansi.StylePrimitive{Color: sp(colPink)}
	chroma.KeywordType = ansi.StylePrimitive{Color: sp(colAccent2)}
	chroma.NameFunction = ansi.StylePrimitive{Color: sp(colGreen)}
	chroma.NameBuiltin = ansi.StylePrimitive{Color: sp(colAccent2)}
	chroma.LiteralString = ansi.StylePrimitive{Color: sp(colAmber)}
	chroma.LiteralNumber = ansi.StylePrimitive{Color: sp(colPink)}
	chroma.Operator = ansi.StylePrimitive{Color: sp(colPink)}
	chroma.Punctuation = ansi.StylePrimitive{Color: sp("#A9A6C4")}
	chroma.GenericInserted = ansi.StylePrimitive{Color: sp(colGreen)}
	chroma.GenericDeleted = ansi.StylePrimitive{Color: sp(colRed)}
	chroma.Background = ansi.StylePrimitive{BackgroundColor: sp("#1B1A2B")}
	s.CodeBlock = ansi.StyleCodeBlock{
		StyleBlock: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{Color: sp(colCode)},
			Margin:         up(1),
		},
		Chroma: &chroma,
	}

	s.Table = ansi.StyleTable{
		StyleBlock:      ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{}},
		CenterSeparator: sp("┼"),
		ColumnSeparator: sp("│"),
		RowSeparator:    sp("─"),
	}
	return s
}()

var (
	mdMu        sync.Mutex
	mdRenderers = map[int]*glamour.TermRenderer{}
)

// mdRenderer returns a cached glamour renderer wrapping at width.
func mdRenderer(width int) *glamour.TermRenderer {
	mdMu.Lock()
	defer mdMu.Unlock()
	if r, ok := mdRenderers[width]; ok {
		return r
	}
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(mdStyle),
		glamour.WithWordWrap(width),
		glamour.WithColorProfile(lipgloss.ColorProfile()),
		glamour.WithEmoji(),
	)
	if err != nil {
		return nil
	}
	mdRenderers[width] = r
	return r
}

// renderMarkdown renders text as styled terminal markdown, falling back to
// plain wrapped text if glamour fails.
func renderMarkdown(text string, width int) string {
	width = max(width, 10)
	// Tabs (common in code blocks) have no fixed cell width and break layout.
	text = strings.ReplaceAll(text, "\t", "    ")
	if r := mdRenderer(width); r != nil {
		if out, err := r.Render(text); err == nil {
			return trimBlankLines(out)
		}
	}
	return textStyle.Render(wrap(text, width))
}

// trimBlankLines drops leading/trailing lines that are only whitespace
// (glamour pads blocks with them).
func trimBlankLines(s string) string {
	lines := strings.Split(s, "\n")
	blank := func(l string) bool { return strings.TrimSpace(xansi.Strip(l)) == "" }
	for len(lines) > 0 && blank(lines[0]) {
		lines = lines[1:]
	}
	for len(lines) > 0 && blank(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}
