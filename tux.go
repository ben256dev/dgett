package main

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

//go:embed dgett.tux
var tuxFile string

var tux, styles = parseTux(tuxFile)

var tags = tagReplacer(styles)

var (
	headerRegexp = regexp.MustCompile(`^\[([a-z0-9._-]+)\]$`)
	varRegexp    = regexp.MustCompile(`\{([a-z_][a-z0-9_]*)\}`)
	letRegexp    = regexp.MustCompile(`^let ([a-z][a-z0-9._-]*) *= *([^ ].*?)(?: +# .*)?$`)
	hexRegexp    = regexp.MustCompile(`^#([0-9a-fA-F]{2})([0-9a-fA-F]{2})([0-9a-fA-F]{2})$`)
)

const reset = "\033[0m"

const hintColumn = 40

// parseTux reads dgett.tux: the let lines before the first header, as
// escape sequences by name, and the messages, by [key] header. Any other
// text before the first header is notes.
func parseTux(raw string) (map[string]string, map[string]string) {
	out, styles := map[string]string{}, map[string]string{}
	key := ""
	var body []string
	flush := func() {
		if key == "" {
			return
		}
		for len(body) > 0 && strings.TrimSpace(body[len(body)-1]) == "" {
			body = body[:len(body)-1]
		}
		out[key] = strings.Join(body, "\n")
	}
	for _, line := range strings.Split(raw, "\n") {
		if m := headerRegexp.FindStringSubmatch(line); m != nil {
			flush()
			key, body = m[1], nil
			continue
		}
		if key != "" {
			body = append(body, line)
		} else if m := letRegexp.FindStringSubmatch(line); m != nil {
			code, err := sgr(m[2])
			if err != nil {
				panic(fmt.Sprintf("dgett.tux: let %s: %v", m[1], err))
			}
			styles[m[1]] = code
		}
	}
	flush()
	return out, styles
}

// sgr turns a let's value into an escape sequence: bold, italic, underline,
// a 256-color number (0-15 in the terminal's own palette) or #rrggbb.
func sgr(value string) (string, error) {
	var codes []string
	for _, w := range strings.Fields(value) {
		switch w {
		case "bold":
			codes = append(codes, "1")
		case "italic":
			codes = append(codes, "3")
		case "underline":
			codes = append(codes, "4")
		default:
			if m := hexRegexp.FindStringSubmatch(w); m != nil {
				r, _ := strconv.ParseUint(m[1], 16, 8)
				g, _ := strconv.ParseUint(m[2], 16, 8)
				b, _ := strconv.ParseUint(m[3], 16, 8)
				codes = append(codes, fmt.Sprintf("38;2;%d;%d;%d", r, g, b))
				continue
			}
			n, err := strconv.Atoi(w)
			switch {
			case err != nil || n < 0 || n > 255:
				return "", fmt.Errorf("%q is not bold, italic, underline, 0-255 or #rrggbb", w)
			case n < 8:
				codes = append(codes, strconv.Itoa(30+n))
			case n < 16:
				codes = append(codes, strconv.Itoa(90+n-8))
			default:
				codes = append(codes, "38;5;"+strconv.Itoa(n))
			}
		}
	}
	return "\033[" + strings.Join(codes, ";") + "m", nil
}

// tagReplacer turns <name> and </name> into a let's escape sequence and the
// reset, for every let name.
func tagReplacer(styles map[string]string) *strings.Replacer {
	var pairs []string
	for name, code := range styles {
		pairs = append(pairs, "<"+name+">", code, "</"+name+">", reset)
	}
	return strings.NewReplacer(pairs...)
}

// style returns the escape sequence of a let in dgett.tux.
func style(name string) string {
	return styles[name]
}

// msg renders the message key with name, value pairs, without a trailing
// newline. A []string value repeats its line once per element.
func msg(key string, kv ...any) string {
	body, ok := tux[key]
	if !ok {
		return "[missing message " + key + "]"
	}
	vars := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		vars[kv[i].(string)] = kv[i+1]
	}
	var out []string
	for _, line := range strings.Split(body, "\n") {
		n := -1
		for _, m := range varRegexp.FindAllStringSubmatch(line, -1) {
			if list, ok := vars[m[1]].([]string); ok && (n < 0 || len(list) < n) {
				n = len(list)
			}
		}
		if n < 0 {
			out = append(out, renderLine(line, vars, 0, nil))
			continue
		}
		// Each list is padded to its longest value, so the lines it repeats
		// line up in columns.
		pad := map[string]int{}
		for _, m := range varRegexp.FindAllStringSubmatch(line, -1) {
			if list, ok := vars[m[1]].([]string); ok {
				for _, v := range list[:n] {
					pad[m[1]] = max(pad[m[1]], width(v))
				}
			}
		}
		for i := 0; i < n; i++ {
			out = append(out, renderLine(line, vars, i, pad))
		}
	}
	for i := range out {
		out[i] = trailingSpace.ReplaceAllString(out[i], "$1")
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	return strings.ReplaceAll(strings.Join(out, "\n"), reset+"\n"+style("hint"), "\n")
}

// trailingSpace is spaces at the end of a line, before any closing escapes.
var trailingSpace = regexp.MustCompile(` +((?:\033\[[0-9;]*m)*)$`)

// renderLine fills in one line of a message, taking item i of each list,
// padded to pad[name] columns.
func renderLine(line string, vars map[string]any, i int, pad map[string]int) string {
	sub := func(s string) string {
		return varRegexp.ReplaceAllStringFunc(s, func(m string) string {
			name := m[1 : len(m)-1]
			v, ok := vars[name]
			if !ok {
				return m
			}
			if list, ok := v.([]string); ok {
				return list[i] + strings.Repeat(" ", pad[name]-width(list[i]))
			}
			return fmt.Sprint(v)
		})
	}
	if line == "$" {
		return ""
	}
	if rest, ok := strings.CutPrefix(line, "$ "); ok {
		return style("hint") + hintText(sub(rest)) + reset
	}
	return sub(tags.Replace(line))
}

// hintText lines up a "command # comment" hint at hintColumn, or puts the
// comment above a command too long for it.
func hintText(s string) string {
	cmd, comment, ok := strings.Cut(s, " # ")
	cmd = strings.TrimRight(cmd, " ")
	if !ok || strings.TrimSpace(comment) == "" {
		return cmd
	}
	if cmd == "" {
		return "# " + comment
	}
	if len(cmd) < hintColumn {
		return fmt.Sprintf("%-*s# %s", hintColumn, cmd, comment)
	}
	return "# " + comment + "\n" + cmd
}

// say prints a message to stderr.
func say(key string, kv ...any) {
	fmt.Fprintln(os.Stderr, msg(key, kv...))
}

// sayOut prints a message to stdout.
func sayOut(key string, kv ...any) {
	fmt.Println(msg(key, kv...))
}

// msgErr returns a message as an error.
func msgErr(key string, kv ...any) error {
	return errors.New(msg(key, kv...))
}

// fatal prints a message to stderr and exits 1.
func fatal(key string, kv ...any) {
	say(key, kv...)
	exit(1)
}

// hint renders a message for Response.Hint, which is printed as is.
func hint(key string, kv ...any) string {
	return msg(key, kv...) + "\n"
}

// errHint splits a message at its first blank line into a Response's Error
// and Hint, so the client prints them apart.
func errHint(key string, kv ...any) (string, string) {
	m := msg(key, kv...)
	e, h, ok := strings.Cut(m, "\n\n")
	if !ok {
		return m, ""
	}
	return e, "\n" + h + "\n"
}
