package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/lgforsberg/bifrost/mail"
)

// defaultTokenTimeout bounds a token helper that the account has not given a
// timeout of its own. It is generous for a command that reads a cached token
// off disk or asks a local agent, and far too short for one that waits on a
// person, which is the intent: the CLI never blocks on interactive input, so
// neither may a helper it runs.
const defaultTokenTimeout = 30 * time.Second

// tokenWaitDelay is how long a helper's output is waited for once the helper
// itself is gone: stopped at its deadline, or finished. Anything the helper
// started inherits its output and keeps it open, and reading to the end of it
// means waiting for that program too, however long it runs. After this long
// the output is closed and what has been read is what there is.
const tokenWaitDelay = 2 * time.Second

// maxStderrDetail caps how much of a failing helper's diagnostics is kept.
// Enough to carry a real message, not enough to bury the reader under a stack
// trace or a usage screen.
const maxStderrDetail = 500

// TokenCommandError is a token command that ran and gave no usable token.
//
// What the helper wrote to its standard error is kept in Output and is not
// part of the error's text. A helper's diagnostics are its own, and they have
// been known to include the token that would not refresh or the request that
// carried it. The error's text goes wherever errors go: stderr, the JSON a
// caller stores, an agent's transcript. Output is for someone who asks, which
// on the command line is --verbose.
type TokenCommandError struct {
	// Command is the program that was run.
	Command string
	// Output is what it wrote to standard error, trimmed and capped.
	Output string

	reason string
	cause  error
}

func (e *TokenCommandError) Error() string {
	msg := "token command " + e.Command + " " + e.reason
	if e.cause != nil {
		msg += ": " + e.cause.Error()
	}
	if e.Output != "" {
		msg += " (it printed diagnostics, which --verbose shows)"
	}
	return msg
}

// Unwrap makes the error an authentication failure, and whatever the run
// itself failed with.
func (e *TokenCommandError) Unwrap() []error {
	if e.cause != nil {
		return []error{e.cause, mail.ErrAuthFailed}
	}
	return []error{mail.ErrAuthFailed}
}

// tokenCommandSource returns a TokenSource that runs argv and reads an access
// token from its standard output.
//
// The command is a list of arguments rather than a string for a shell to
// split. It costs a little convenience in the config file and removes a class
// of problem entirely: no quoting rules to get wrong, and no path to shell
// interpretation of a value that came out of a file.
//
// Delegating to a command is the whole design. Acquiring an OAuth token means
// provider-specific endpoints, client registrations and scopes, plus a
// browser consent step at least once, and a refresh token to keep safe
// afterwards. Bifrost would have to become a secrets store and pick sides
// between providers to do that itself, and it would have to prompt, which it
// does not do. A command composes with whatever already holds the
// credentials: gcloud, az, a password manager's CLI, a refresher on a timer.
func tokenCommandSource(argv []string, timeout time.Duration) mail.TokenSource {
	if timeout <= 0 {
		timeout = defaultTokenTimeout
	}
	name := expandTilde(argv[0])
	args := argv[1:]

	return func(ctx context.Context) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		cmd := exec.CommandContext(ctx, name, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		// No stdin: a helper that decides to prompt should fail rather than
		// wait, and Bifrost's own stdin may be a message body being piped in.
		cmd.Stdin = nil
		cmd.WaitDelay = tokenWaitDelay

		err := cmd.Run()
		if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
			// The helper exited cleanly and in time; it is something it
			// left running that still held its output. Whatever it printed
			// before exiting is its answer.
			err = nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return "", fmt.Errorf("token command %s did not finish within %s: %w",
					name, timeout, mail.ErrAuthFailed)
			}
			return "", &TokenCommandError{Command: name, Output: stderrDetail(stderr.String()), reason: "failed", cause: err}
		}

		token := strings.TrimSpace(stdout.String())
		if token == "" {
			return "", &TokenCommandError{Command: name, Output: stderrDetail(stderr.String()), reason: "printed no token"}
		}
		// A helper that prints a banner, or the whole JSON token response,
		// would otherwise send the lot as a credential and get back a
		// refusal that says nothing about the real mistake.
		if strings.ContainsAny(token, "\r\n") {
			return "", fmt.Errorf("token command %s printed more than one line, want the access token alone: %w",
				name, mail.ErrAuthFailed)
		}
		return token, nil
	}
}

// stderrDetail is a helper's diagnostics as they are kept: trimmed, and cut
// off where they stop being a message.
func stderrDetail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxStderrDetail {
		s = s[:maxStderrDetail] + "..."
	}
	return s
}

// validateAuth checks that an account's authentication settings make sense
// together, so a mistake is reported when the config is read rather than
// after a connection has been opened and refused.
//
// Settings that do nothing are rejected rather than ignored: a password left
// beside a token mechanism, or a token command with no mechanism to use it,
// both read as working configuration and are not.
func validateAuth(acct accountJSON) error {
	mechanism := strings.ToLower(strings.TrimSpace(acct.AuthMechanism))

	if mechanism == mail.AuthPassword {
		if len(acct.TokenCommand) > 0 {
			return fmt.Errorf("tokenCommand is set but authMechanism is not, so the token would never be used; set authMechanism to %q: %w",
				mail.AuthXOAuth2, mail.ErrInvalidConfig)
		}
		return nil
	}

	if mechanism != mail.AuthXOAuth2 && mechanism != mail.AuthOAuthBearer {
		return fmt.Errorf("authMechanism %q is not one Bifrost knows, want %q or %q: %w",
			acct.AuthMechanism, mail.AuthXOAuth2, mail.AuthOAuthBearer, mail.ErrInvalidConfig)
	}
	if len(acct.TokenCommand) == 0 || strings.TrimSpace(acct.TokenCommand[0]) == "" {
		return fmt.Errorf("authMechanism %q needs a tokenCommand to get a token from: %w",
			mechanism, mail.ErrInvalidConfig)
	}
	if acct.Password != "" || acct.PasswordFile != "" {
		return fmt.Errorf("authMechanism %q is set, so the password would never be used; remove password and passwordFile: %w",
			mechanism, mail.ErrInvalidConfig)
	}
	return nil
}
