package output

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

func PrintJSON(w io.Writer, data any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(data)
}

// PrintTable prints rows under headers, in columns. Every cell is passed
// through Line first: what is in a cell is, more often than not, something a
// stranger wrote, and a cell is one line of one row.
func PrintTable(w io.Writer, headers []string, rows [][]string) {
	if len(rows) == 0 {
		return
	}

	clean := make([][]string, len(rows))
	for r, row := range rows {
		clean[r] = make([]string, len(row))
		for i, cell := range row {
			clean[r][i] = Line(cell)
		}
	}

	// Widths are counted in characters. Counted in bytes, a column holding
	// "Årsmöte" came out narrower on screen than the same column a row down.
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, row := range clean {
		for i, cell := range row {
			if n := utf8.RuneCountInString(cell); i < len(widths) && n > widths[i] {
				widths[i] = n
			}
		}
	}

	pad := func(cell string, width int) string {
		if n := utf8.RuneCountInString(cell); n < width {
			return cell + strings.Repeat(" ", width-n)
		}
		return cell
	}

	// Header
	for i, h := range headers {
		if i > 0 {
			fmt.Fprint(w, "  ")
		}
		fmt.Fprint(w, pad(h, widths[i]))
	}
	fmt.Fprintln(w)

	// Separator
	for i, width := range widths {
		if i > 0 {
			fmt.Fprint(w, "  ")
		}
		fmt.Fprint(w, strings.Repeat("-", width))
	}
	fmt.Fprintln(w)

	// Rows
	for _, row := range clean {
		for i, cell := range row {
			if i > 0 {
				fmt.Fprint(w, "  ")
			}
			if i < len(widths) {
				fmt.Fprint(w, pad(cell, widths[i]))
			} else {
				fmt.Fprint(w, cell)
			}
		}
		fmt.Fprintln(w)
	}
}

// Line makes s safe to print as one line of human-readable output.
//
// Output for people goes to a terminal, and a terminal obeys what it is
// sent: an escape sequence can clear the screen, move the cursor back over
// lines already printed, or set the window title, and a line break in a
// subject starts what looks like a line of its own. Most of what this program
// prints was written by whoever sent the mail. So every control character is
// replaced by something that can be seen and does nothing: the Unicode
// picture of it for the ASCII ones (␛ for escape, ␊ for a line feed), and the
// replacement character for the rest and for bytes that are not UTF-8.
//
// JSON output does not need this, the encoder escapes them, and --raw must
// not have it.
func Line(s string) string {
	return visible(s, false)
}

// Text is Line for text that has lines of its own, a message body: line
// breaks and tabs are kept, and CRLF becomes a line break. A carriage return
// on its own is not kept, since what it does on a terminal is let the rest
// of the line overwrite the start of it.
func Text(s string) string {
	return visible(strings.ReplaceAll(s, "\r\n", "\n"), true)
}

func visible(s string, multiline bool) string {
	clean := true
	for i := 0; i < len(s); i++ {
		if b := s[i]; b < 0x20 || b >= 0x7f {
			clean = false
			break
		}
	}
	if clean {
		return s
	}

	var out strings.Builder
	out.Grow(len(s) + 8)
	for _, r := range s {
		switch {
		case multiline && (r == '\n' || r == '\t'):
			out.WriteRune(r)
		case r < 0x20:
			// U+2400 onwards are pictures of the control characters, in
			// the same order.
			out.WriteRune(0x2400 + r)
		case r == 0x7f:
			out.WriteRune(0x2421)
		case r >= 0x80 && r < 0xa0:
			out.WriteRune(utf8.RuneError)
		default:
			// Ranging over a string yields RuneError for a byte that is
			// not UTF-8, which is what should be shown for it.
			out.WriteRune(r)
		}
	}
	return out.String()
}
