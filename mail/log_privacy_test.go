package mail

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

// Verbose logs are kept: by an agent's harness, in a terminal's scrollback,
// in a bug report. Who a message was sent to is not theirs to keep, the blind
// recipients least of all. The log says how many there were.
func TestSend_DebugLogCountsRecipientsWithoutNamingThem(t *testing.T) {
	smtpSrv := newTestSMTPServer(t, smtpFailures{})
	client, user := newTestIMAPClient(t, AccountConfig{})
	if err := user.Create("Sent", nil); err != nil {
		t.Fatalf("creating Sent: %v", err)
	}

	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))

	opts := testSendOptions("Quarterly numbers")
	opts.Cc = []Address{{Address: "carol@example.com"}}
	opts.Bcc = []Address{{Address: "hidden-auditor@example.net"}}

	if _, err := Send(context.Background(), smtpAccount(smtpSrv), client, opts, true, logger); err != nil {
		t.Fatalf("Send: %v", err)
	}

	got := log.String()
	for _, address := range []string{"hidden-auditor@example.net", "carol@example.com", "bob@example.com"} {
		if strings.Contains(got, address) {
			t.Errorf("the debug log names %s:\n%s", address, got)
		}
	}
	if !strings.Contains(got, "recipients=3") {
		t.Errorf("the debug log does not say how many recipients there were:\n%s", got)
	}
}
