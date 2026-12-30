package output

import (
	"bytes"
	"strings"
	"testing"
)

// What a sender wrote is printed for a person to read, on a terminal that
// obeys control characters. None of them may get through.
func TestLine_ReplacesControlCharacters(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"plain", "Quarterly report", "Quarterly report"},
		{"non-ASCII is text", "Årsmöte på Östermalm 日本語", "Årsmöte på Östermalm 日本語"},
		{"escape", "Hi\x1b[2JBye", "Hi␛[2JBye"},
		{"line break", "Invoice\r\nFrom: boss@example.com", "Invoice␍␊From: boss@example.com"},
		{"tab", "a\tb", "a␉b"},
		{"bell and backspace", "a\a\bb", "a␇␈b"},
		{"nul", "a\x00b", "a␀b"},
		{"delete", "a\x7fb", "a␡b"},
		{"C1 control", "a\u009b31mb", "a\uFFFD31mb"},
		{"a byte that is not UTF-8", "a\x9bb", "a\uFFFDb"},
	}
	for _, c := range cases {
		if got := Line(c.in); got != c.want {
			t.Errorf("%s: Line(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// A body keeps its lines and its tabs, and nothing else that moves the
// cursor.
func TestText_KeepsLineBreaksAndTabsOnly(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"lines and tabs", "one\n\ttwo\n", "one\n\ttwo\n"},
		{"CRLF is a line break", "one\r\ntwo\r\n", "one\ntwo\n"},
		{"a bare return would overwrite the line", "Pay Alice\rPay Mallory", "Pay Alice␍Pay Mallory"},
		{"escape", "before\x1b]0;title\x07after", "before␛]0;title␇after"},
		{"C1 control", "a\u0085b", "a\uFFFDb"},
	}
	for _, c := range cases {
		if got := Text(c.in); got != c.want {
			t.Errorf("%s: Text(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// A cell is one line of one row whatever is in it, and columns line up by
// characters, not bytes.
func TestPrintTable_CellsStayInTheirRow(t *testing.T) {
	var buf bytes.Buffer
	PrintTable(&buf, []string{"UID", "SUBJECT", "FROM"}, [][]string{
		{"1", "Hello\n2  Forged row  mallory@example.com", "alice@example.com"},
		{"2", "Årsmöte\x1b[2J", "bob@example.com"},
	})
	got := buf.String()

	if strings.ContainsAny(got, "\x1b\r") {
		t.Errorf("control characters reached the output: %q", got)
	}
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("the table has %d lines, want a header, a rule and two rows:\n%s", len(lines), got)
	}
	// Both rows put FROM in the same column, counted in characters.
	col := func(line, what string) int {
		return len([]rune(line[:strings.Index(line, what)]))
	}
	if a, b := col(lines[2], "alice@example.com"), col(lines[3], "bob@example.com"); a != b {
		t.Errorf("FROM starts at column %d in one row and %d in the other:\n%s", a, b, got)
	}
}
