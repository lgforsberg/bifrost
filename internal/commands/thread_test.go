package commands

import (
	"fmt"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"

	"github.com/lgforsberg/bifrost/internal/testimap"
)

func threadRaw(id, parent, subject string, hour int) string {
	raw := "From: alice@example.com\r\nTo: " + testAddress + "\r\nSubject: " + subject + "\r\n" +
		"Message-ID: <" + id + "@example.com>\r\n" +
		fmt.Sprintf("Date: Mon, 01 Jun 2026 %02d:00:00 +0000\r\n", hour)
	if parent != "" {
		raw += "In-Reply-To: <" + parent + "@example.com>\r\nReferences: <" + parent + "@example.com>\r\n"
	}
	return raw + "\r\nBody of " + subject + "\r\n"
}

// A thread that could not be searched in full says so: on stderr in either
// output mode, and in the JSON itself for a caller that asks for it.
func TestThread_SaysWhenItMayBeIncomplete(t *testing.T) {
	c := newTestCLIWithHooks(t, testimap.Hooks{
		OnSearch: func(mailbox string) error {
			if mailbox == "Sent" {
				return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Temporary failure"}
			}
			return nil
		},
	})
	uid := c.seedRaw(t, "INBOX", threadRaw("one", "", "Proposal", 9))
	c.seedRaw(t, "Sent", threadRaw("two", "one", "Re: Proposal", 10))

	// The plain array, as before, with the warning beside it.
	if err := Thread(c.g, []string{"--folders", "INBOX,Sent", fmt.Sprint(uid)}); err != nil {
		t.Fatalf("thread: %v", err)
	}
	if got := c.decodeArray(t); len(got) != 1 {
		t.Errorf("thread has %d messages, want the one that could be found", len(got))
	}
	if !strings.Contains(c.err.String(), "warning: thread may be incomplete") || !strings.Contains(c.err.String(), "Sent") {
		t.Errorf("stderr %q does not say the thread may be incomplete", c.err.String())
	}

	// With the warnings in the result.
	c.out.Reset()
	c.err.Reset()
	if err := Thread(c.g, []string{"--folders", "INBOX,Sent", "--with-warnings", fmt.Sprint(uid)}); err != nil {
		t.Fatalf("thread --with-warnings: %v", err)
	}
	obj := c.decodeObject(t)
	hasKeys(t, obj, "messages", "warnings")
	if warnings, _ := obj["warnings"].([]any); len(warnings) != 1 || !strings.Contains(fmt.Sprint(warnings[0]), "Sent") {
		t.Errorf("warnings = %v, want one naming Sent", obj["warnings"])
	}
}

// A complete thread has nothing to say, and --with-warnings shows that as an
// empty list a caller can test, not a missing key.
func TestThread_CompleteThreadHasNoWarnings(t *testing.T) {
	c := newTestCLI(t)
	uid := c.seedRaw(t, "INBOX", threadRaw("one", "", "Proposal", 9))
	c.seedRaw(t, "INBOX", threadRaw("two", "one", "Re: Proposal", 10))

	if err := Thread(c.g, []string{"--with-warnings", fmt.Sprint(uid)}); err != nil {
		t.Fatalf("thread: %v", err)
	}
	obj := c.decodeObject(t)
	if messages, _ := obj["messages"].([]any); len(messages) != 2 {
		t.Errorf("thread has %d messages, want 2", len(messages))
	}
	if warnings, ok := obj["warnings"].([]any); !ok || len(warnings) != 0 {
		t.Errorf("warnings = %v, want an empty list", obj["warnings"])
	}
	if c.err.Len() != 0 {
		t.Errorf("stderr has %q, want nothing", c.err.String())
	}
}
