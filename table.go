package main

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// escapes matches an OSC 8 hyperlink opener or closer, or an SGR style
// sequence, none of which take columns.
var escapes = regexp.MustCompile("\033]8;;[^\033]*\033\\\\|\033\\[[0-9;]*m")

// width is the columns text takes, not counting escape sequences.
func width(text string) int {
	return utf8.RuneCountInString(escapes.ReplaceAllString(text, ""))
}

// hyperlink makes text a link to url in terminals that support OSC 8.
func hyperlink(url, text string) string {
	return "\033]8;;" + url + "\033\\" + text + "\033]8;;\033\\"
}

// cell is one table cell: plain text, and the escape codes to color it with
// (style, from the lets in dgett.tux).
type cell struct {
	text, style string
}

// renderTable draws a box around headers and rows, with title written into
// the top border. Widths are measured on the plain text, so styles never
// break alignment.
func renderTable(title string, headers []string, rows [][]cell) string {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, row := range rows {
		for i, c := range row {
			widths[i] = max(widths[i], width(c.text))
		}
	}

	label := []rune(" " + title + " ")
	if title != "" {
		// "┌─" + label + "─┐" must fit inside the top border.
		total := 1
		for _, w := range widths {
			total += w + 3
		}
		if need := len(label) + 4; total < need {
			widths[len(widths)-1] += need - total
		}
	}

	border := func(left, mid, right string) []rune {
		var b strings.Builder
		b.WriteString(left)
		for i, w := range widths {
			if i > 0 {
				b.WriteString(mid)
			}
			b.WriteString(strings.Repeat("─", w+2))
		}
		b.WriteString(right)
		return []rune(b.String())
	}
	bar := style("table.border") + "│" + reset
	line := func(cells []cell) string {
		var b strings.Builder
		b.WriteString(bar)
		for i, w := range widths {
			c := cell{}
			if i < len(cells) {
				c = cells[i]
			}
			b.WriteString(" ")
			if c.style != "" {
				b.WriteString(c.style + c.text + reset)
			} else {
				b.WriteString(c.text)
			}
			b.WriteString(strings.Repeat(" ", w-width(c.text)+1))
			b.WriteString(bar)
		}
		return b.String()
	}

	dim := func(r []rune) string { return style("table.border") + string(r) + reset }
	var out strings.Builder
	top := border("┌", "┬", "┐")
	if title != "" {
		// Centered between the corners; junctions under it are hidden.
		start := 1 + (len(top)-2-len(label))/2
		out.WriteString(dim(top[:start]) + style("table.title") + string(label) + reset + dim(top[start+len(label):]))
	} else {
		out.WriteString(dim(top))
	}
	out.WriteString("\n")
	head := make([]cell, len(headers))
	for i, h := range headers {
		head[i] = cell{h, style("table.header")}
	}
	out.WriteString(line(head) + "\n")
	out.WriteString(dim(border("├", "┼", "┤")) + "\n")
	for _, row := range rows {
		out.WriteString(line(row) + "\n")
	}
	out.WriteString(dim(border("└", "┴", "┘")) + "\n")
	return out.String()
}
