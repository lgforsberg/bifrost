package commands

import (
	"fmt"
	"strings"
	"testing"
)

// hostileRaw is a message whose every sender-controlled part carries terminal
// controls: an escape sequence in the subject, the sender's name and the
// attachment's name, and in the body an escape sequence and a carriage
// return that would overwrite the line before it.
const hostileRaw = "From: =?utf-8?q?Alice=1B[2J?= <alice@example.com>\r\n" +
	"To: user@example.com\r\n" +
	"Subject: =?utf-8?q?Invoice=1B]0;owned=07_due=0D=0AFrom:_boss?=\r\n" +
	"Message-ID: <hostile@example.com>\r\n" +
	"Date: Mon, 01 Jun 2026 09:00:00 +0000\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=b\r\n" +
	"\r\n" +
	"--b\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Pay Alice=0DPay Mallory=1B[1A=1B[2K\r\n" +
	"second line\r\n" +
	"--b\r\n" +
	"Content-Type: application/octet-stream\r\n" +
	"Content-Disposition: attachment; filename*=utf-8''report%1B%5B2J.pdf\r\n" +
	"\r\n" +
	"data\r\n" +
	"--b--\r\n"

// Human-readable output goes to a terminal, which obeys escape sequences. No
// command may pass one through from a message.
func TestHumanOutput_CarriesNoControlCharactersFromAMessage(t *testing.T) {
	c := newTestCLI(t)
	c.g.JSON = false
	uid := c.seedRaw(t, "INBOX", hostileRaw)
	id := fmt.Sprint(uid)

	commands := []struct {
		name string
		run  func() error
	}{
		{"inbox", func() error { return Inbox(c.g, nil) }},
		{"search", func() error { return Search(c.g, []string{"--subject", "Invoice"}) }},
		{"read", func() error { return Read(c.g, []string{"--peek", id}) }},
		{"thread", func() error { return Thread(c.g, []string{id}) }},
	}
	for _, cmd := range commands {
		c.out.Reset()
		c.err.Reset()
		if err := cmd.run(); err != nil {
			t.Fatalf("%s: %v", cmd.name, err)
		}
		for stream, got := range map[string]string{"stdout": c.out.String(), "stderr": c.err.String()} {
			if strings.ContainsAny(got, "\x1b\r\a") {
				t.Errorf("%s wrote control characters to %s: %q", cmd.name, stream, got)
			}
		}
		if !strings.Contains(c.out.String(), "Invoice") {
			t.Errorf("%s did not show the message: %q", cmd.name, c.out.String())
		}
	}

	// The body keeps its line breaks.
	c.out.Reset()
	if err := Read(c.g, []string{"--peek", id}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.out.String(), "\nsecond line\n") {
		t.Errorf("the body lost its line structure: %q", c.out.String())
	}
	// The subject is one line: what follows its line break is not a header
	// line of its own.
	for _, line := range strings.Split(c.out.String(), "\n") {
		if strings.HasPrefix(line, "From:") && strings.Contains(line, "boss") {
			t.Errorf("the subject's second line reads as a header: %q", line)
		}
	}
}

// --raw is the message as it is, for a file or another program. It is not
// touched.
func TestReadRaw_IsStillByteExact(t *testing.T) {
	c := newTestCLI(t)
	c.g.JSON = false
	uid := c.seedRaw(t, "INBOX", hostileRaw)

	if err := Read(c.g, []string{"--peek", "--raw", fmt.Sprint(uid)}); err != nil {
		t.Fatal(err)
	}
	if c.out.String() != hostileRaw {
		t.Errorf("--raw wrote %q, want the message as it was stored", c.out.String())
	}
}
