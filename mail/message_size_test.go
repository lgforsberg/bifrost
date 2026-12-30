package mail

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// MessageSize is for deciding whether a message is worth fetching at all, so
// it has to agree with what a fetch would bring back, and it must not count
// as reading the message.
func TestMessageSize_IsTheSizeOfTheWholeMessage(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	raw := "From: alice@example.com\r\n" +
		"To: " + testIMAPUser + "\r\n" +
		"Subject: Large\r\n" +
		"\r\n" +
		strings.Repeat("0123456789abcdef\r\n", 4096)
	uid := appendRawTestMessage(t, client, "INBOX", raw, nil)

	size, err := client.MessageSize(ctx, "INBOX", uid)
	if err != nil {
		t.Fatalf("MessageSize: %v", err)
	}
	if size != int64(len(raw)) {
		t.Errorf("MessageSize = %d, want %d", size, len(raw))
	}

	source, err := client.FetchRaw(ctx, "INBOX", uid, true)
	if err != nil {
		t.Fatalf("FetchRaw: %v", err)
	}
	if size != int64(len(source)) {
		t.Errorf("MessageSize = %d, but the message fetched is %d bytes", size, len(source))
	}

	flags, err := client.FetchFlags(ctx, "INBOX", uid)
	if err != nil {
		t.Fatalf("FetchFlags: %v", err)
	}
	if slices.Contains(flags, "\\Seen") {
		t.Errorf("asking for the size marked the message read: flags %v", flags)
	}
}

func TestMessageSize_SaysWhenThereIsNoSuchMessage(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	uid := appendTestMessage(t, client, "INBOX", "Only one")

	if _, err := client.MessageSize(ctx, "INBOX", uid+1); !errors.Is(err, ErrNotFound) {
		t.Errorf("a UID that is not there: error = %v, want ErrNotFound", err)
	}
	if _, err := client.MessageSize(ctx, "INBOX", 0); !errors.Is(err, ErrInvalidUID) {
		t.Errorf("UID 0: error = %v, want ErrInvalidUID", err)
	}
	if _, err := client.MessageSize(ctx, "No Such Folder", uid); !errors.Is(err, ErrNotFound) {
		t.Errorf("a folder that is not there: error = %v, want ErrNotFound", err)
	}
}
