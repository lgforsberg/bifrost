package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lgforsberg/bifrost/mail"
)

func TestTokenCommandSource(t *testing.T) {
	tests := []struct {
		name      string
		argv      []string
		want      string
		wantErr   string
		wantIsErr error
	}{
		{
			name: "reads the token from stdout",
			argv: []string{"sh", "-c", "printf ya29.a0AfH6"},
			want: "ya29.a0AfH6",
		},
		{
			// Nearly every way of printing a token adds a newline.
			name: "surrounding whitespace is not part of the token",
			argv: []string{"sh", "-c", "echo '  ya29.a0AfH6  '"},
			want: "ya29.a0AfH6",
		},
		{
			name: "arguments reach the command",
			argv: []string{"sh", "-c", "printf %s \"$1\"", "sh", "from-argv"},
			want: "from-argv",
		},
		{
			name:      "a failing command reports how it ended",
			argv:      []string{"sh", "-c", "echo 'refresh token expired' >&2; exit 3"},
			wantErr:   "exit status 3",
			wantIsErr: mail.ErrAuthFailed,
		},
		{
			name:      "printing nothing is an error, not an empty token",
			argv:      []string{"sh", "-c", "exit 0"},
			wantErr:   "printed no token",
			wantIsErr: mail.ErrAuthFailed,
		},
		{
			// A helper that prints the whole JSON token response, or a banner
			// above the token, would otherwise send the lot as a credential.
			name:      "more than one line is refused",
			argv:      []string{"sh", "-c", "echo banner; echo tok"},
			wantErr:   "more than one line",
			wantIsErr: mail.ErrAuthFailed,
		},
		{
			name:      "a command that does not exist",
			argv:      []string{"bifrost-no-such-token-helper"},
			wantErr:   "bifrost-no-such-token-helper",
			wantIsErr: mail.ErrAuthFailed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, err := tokenCommandSource(tt.argv, 10*time.Second)(context.Background())

			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("token source: %v", err)
				}
				if token != tt.want {
					t.Errorf("token = %q, want %q", token, tt.want)
				}
				return
			}

			if err == nil {
				t.Fatalf("token source returned %q, want an error", token)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, tt.wantErr)
			}
			if tt.wantIsErr != nil && !errors.Is(err, tt.wantIsErr) {
				t.Errorf("error = %v, want one wrapping %v", err, tt.wantIsErr)
			}
		})
	}
}

// A helper that waits must be cut off rather than hang the command, because
// nothing is going to arrive to unblock it.
func TestTokenCommandSource_Timeout(t *testing.T) {
	start := time.Now()
	_, err := tokenCommandSource([]string{"sleep", "30"}, 100*time.Millisecond)(context.Background())

	if err == nil {
		t.Fatal("a helper that never finished returned a token")
	}
	if !strings.Contains(err.Error(), "did not finish") {
		t.Errorf("error = %v, want it to say the helper ran out of time", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("waited %s, want the timeout to have applied", elapsed)
	}
}

// The helper gets no stdin, so one that decides to prompt fails instead of
// waiting. Bifrost's own stdin may be a message body being piped in, which is
// the other reason not to hand it over.
func TestTokenCommandSource_NoStdin(t *testing.T) {
	token, err := tokenCommandSource([]string{"sh", "-c", "cat; printf tok"}, 5*time.Second)(context.Background())
	if err != nil {
		t.Fatalf("token source: %v", err)
	}
	if token != "tok" {
		t.Errorf("token = %q, want the helper to have read an immediate EOF", token)
	}
}

func TestValidateAuth(t *testing.T) {
	tests := []struct {
		name    string
		account accountJSON
		wantErr string
	}{
		{
			name:    "a password account",
			account: accountJSON{Password: "p"},
		},
		{
			name: "xoauth2 with a command",
			account: accountJSON{
				AuthMechanism: "xoauth2",
				TokenCommand:  []string{"get-token"},
			},
		},
		{
			name: "oauthbearer with a command",
			account: accountJSON{
				AuthMechanism: "oauthbearer",
				TokenCommand:  []string{"get-token"},
			},
		},
		{
			name: "an unknown mechanism",
			account: accountJSON{
				AuthMechanism: "ntlm",
				TokenCommand:  []string{"get-token"},
			},
			wantErr: "ntlm",
		},
		{
			name:    "a mechanism with nothing to get a token from",
			account: accountJSON{AuthMechanism: "xoauth2"},
			wantErr: "needs a tokenCommand",
		},
		{
			name: "an empty command name",
			account: accountJSON{
				AuthMechanism: "xoauth2",
				TokenCommand:  []string{"  "},
			},
			wantErr: "needs a tokenCommand",
		},
		{
			// Dead settings are refused rather than ignored, so the config
			// cannot say one thing while something else happens.
			name: "a password beside a token mechanism",
			account: accountJSON{
				AuthMechanism: "xoauth2",
				TokenCommand:  []string{"get-token"},
				Password:      "p",
			},
			wantErr: "would never be used",
		},
		{
			name: "a token command with no mechanism to use it",
			account: accountJSON{
				Password:     "p",
				TokenCommand: []string{"get-token"},
			},
			wantErr: "would never be used",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateAuth(tt.account)

			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateAuth: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateAuth accepted %+v, want an error", tt.account)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, tt.wantErr)
			}
			if !errors.Is(err, mail.ErrInvalidConfig) {
				t.Errorf("error = %v, want one wrapping ErrInvalidConfig", err)
			}
		})
	}
}

// An OAuth account needs no password, which is the point: Gmail and
// Microsoft 365 no longer accept one.
func TestLoad_OAuthAccountNeedsNoPassword(t *testing.T) {
	path := writeTestConfig(t, `{
	  "accounts": [{
	    "address": "me@example.com",
	    "imap": { "host": "outlook.office365.com" },
	    "smtp": { "host": "smtp.office365.com" },
	    "authMechanism": "XOAUTH2",
	    "tokenCommand": ["sh", "-c", "printf tok"]
	  }]
	}`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	acct := cfg.Accounts[0]
	if acct.AuthMechanism != mail.AuthXOAuth2 {
		t.Errorf("AuthMechanism = %q, want it normalised to %q", acct.AuthMechanism, mail.AuthXOAuth2)
	}
	if acct.Password != "" {
		t.Errorf("Password = %q, want none", acct.Password)
	}
	if acct.TokenSource == nil {
		t.Fatal("no token source was built from tokenCommand")
	}

	token, err := acct.TokenSource(context.Background())
	if err != nil {
		t.Fatalf("token source: %v", err)
	}
	if token != "tok" {
		t.Errorf("token = %q, want tok", token)
	}
}

func TestLoad_RejectsContradictoryAuth(t *testing.T) {
	path := writeTestConfig(t, `{
	  "accounts": [{
	    "address": "me@example.com",
	    "imap": { "host": "imap.example.com" },
	    "smtp": { "host": "smtp.example.com" },
	    "password": "p",
	    "authMechanism": "xoauth2",
	    "tokenCommand": ["get-token"]
	  }]
	}`)

	if _, err := Load(path); err == nil {
		t.Fatal("Load accepted a password alongside a token mechanism")
	} else if !errors.Is(err, mail.ErrInvalidConfig) {
		t.Errorf("error = %v, want one wrapping ErrInvalidConfig", err)
	}
}

func writeTestConfig(t *testing.T, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("writing the test config: %v", err)
	}
	return path
}

// What a helper prints when it fails is its own business, and helpers have
// been known to print the token they could not refresh, or the request that
// carried it. The error is what ends up on stderr, in JSON and in logs, so it
// says that there are diagnostics and does not repeat them. They are kept
// beside it for whoever asks.
func TestTokenCommandSource_DiagnosticsStayOutOfTheError(t *testing.T) {
	const secret = "ya29.sentinel-do-not-print"

	cases := map[string][]string{
		"a failing helper":          {"sh", "-c", "echo 'refresh failed for token " + secret + "' >&2; exit 1"},
		"a helper printing nothing": {"sh", "-c", "echo 'no token; tried " + secret + "' >&2"},
	}
	for name, argv := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := tokenCommandSource(argv, 10*time.Second)(context.Background())
			if err == nil {
				t.Fatal("want an error")
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error repeats what the helper printed: %v", err)
			}
			if !strings.Contains(err.Error(), "--verbose") {
				t.Errorf("the error does not say how to see the diagnostics: %v", err)
			}
			if !errors.Is(err, mail.ErrAuthFailed) {
				t.Errorf("error = %v, want one wrapping ErrAuthFailed", err)
			}

			var failure *TokenCommandError
			if !errors.As(err, &failure) {
				t.Fatalf("error = %v, want a *TokenCommandError", err)
			}
			if !strings.Contains(failure.Output, secret) {
				t.Errorf("Output = %q, want what the helper printed", failure.Output)
			}
		})
	}
}

// A helper that failed without a word gets no pointer to diagnostics that do
// not exist.
func TestTokenCommandSource_NoDiagnosticsNoHint(t *testing.T) {
	_, err := tokenCommandSource([]string{"sh", "-c", "exit 1"}, 10*time.Second)(context.Background())
	if err == nil || strings.Contains(err.Error(), "--verbose") {
		t.Errorf("error = %v, want one that does not point at --verbose", err)
	}
}

// A helper is often a wrapper script. Stopping the wrapper at the deadline
// does not stop what it started, and that program still holds the wrapper's
// output open. Waiting for the output to close would then wait for it, which
// is the hang the timeout is there to prevent.
func TestTokenCommandSource_TimeoutHoldsWhenTheHelperLeavesAChild(t *testing.T) {
	start := time.Now()
	// The shell runs sleep as a child and waits for it, rather than
	// becoming it, because there is a command after it.
	_, err := tokenCommandSource([]string{"sh", "-c", "sleep 20; true"}, 200*time.Millisecond)(context.Background())

	if err == nil {
		t.Fatal("a helper that never finished returned a token")
	}
	if !strings.Contains(err.Error(), "did not finish within 200ms") {
		t.Errorf("error = %v, want it to say the helper ran out of time", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("waited %s for a helper with a 200ms timeout", elapsed)
	}
}

// A helper that printed its token and exited has done its job, even when
// something it started in the background is still running.
func TestTokenCommandSource_ABackgroundChildDoesNotHoldTheTokenUp(t *testing.T) {
	start := time.Now()
	token, err := tokenCommandSource([]string{"sh", "-c", "printf tok; sleep 20 &"}, 30*time.Second)(context.Background())

	if err != nil {
		t.Fatalf("token source: %v", err)
	}
	if token != "tok" {
		t.Errorf("token = %q, want tok", token)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("waited %s for a helper that had already exited", elapsed)
	}
}

// --timeout is how long to wait for anything, on this run. The helper's
// deadline is decided when the config is read, which is before the flag is
// applied, so applying the flag has to reach the helper too.
func TestSetTimeout_ReachesTheTokenCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	contents := `{
		"accounts": [
			{
				"address": "oauth@example.com",
				"imap": {"host": "imap.example.com"},
				"smtp": {"host": "smtp.example.com"},
				"authMechanism": "xoauth2",
				"tokenCommand": ["sleep", "20"],
				"timeout": "60s"
			},
			{
				"address": "password@example.com",
				"imap": {"host": "imap.example.com"},
				"smtp": {"host": "smtp.example.com"},
				"password": "secret"
			}
		]
	}`
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	cfg.SetTimeout(200 * time.Millisecond)

	for _, acct := range cfg.Accounts {
		if acct.Timeout != 200*time.Millisecond {
			t.Errorf("%s: timeout = %v, want 200ms", acct.Address, acct.Timeout)
		}
	}
	if cfg.Accounts[1].TokenSource != nil {
		t.Errorf("the password account was given a token source")
	}

	start := time.Now()
	_, err = cfg.Accounts[0].TokenSource(context.Background())
	if err == nil || !strings.Contains(err.Error(), "did not finish within 200ms") {
		t.Errorf("error = %v, want the helper cut off at 200ms", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("waited %s, want the timeout from the command line to have applied", elapsed)
	}
}

// A longer timeout on the command line lengthens the helper's too.
func TestSetTimeout_CanLengthenTheTokenCommandsTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	contents := `{
		"accounts": [{
			"address": "oauth@example.com",
			"imap": {"host": "imap.example.com"},
			"smtp": {"host": "smtp.example.com"},
			"authMechanism": "xoauth2",
			"tokenCommand": ["sh", "-c", "sleep 1; printf tok"],
			"timeout": "100ms"
		}]
	}`
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	cfg.SetTimeout(20 * time.Second)

	token, err := cfg.Accounts[0].TokenSource(context.Background())
	if err != nil || token != "tok" {
		t.Errorf("token = %q, error = %v, want the helper given time to finish", token, err)
	}
}
