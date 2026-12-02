package commands

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/lgforsberg/bifrost/internal/helpers"
	"github.com/lgforsberg/bifrost/mail"
)

func TestReply_Draft(t *testing.T) {
	for _, replyAll := range []bool{false, true} {
		t.Run(fmt.Sprintf("all=%t", replyAll), func(t *testing.T) {
			cli := newTestCLI(t)
			original := cli.seedRaw(t, "Archive", "From: alice@example.com\r\n"+
				"Reply-To: list@example.com\r\n"+
				"To: "+testAddress+", bob@example.com\r\nCc: carol@example.com\r\n"+
				"Subject: Re: Project\r\nMessage-ID: <parent@example.com>\r\n"+
				"References: <root@example.com> <middle@example.com>\r\n\r\nOriginal text\r\n")
			// SMTP points at a closed port in newTestCLI: success requires saving
			// without attempting delivery. Put --draft after the UID as agents do.
			args := []string{"--folder", "Archive", "--body", "Reply text", fmt.Sprint(original), "--draft"}
			if replyAll {
				args = append(args, "--all", "--no-quote", "--from", "alias@example.com", "--body-html", "<p>Reply text</p>")
			}
			if err := Reply(cli.g, args); err != nil {
				t.Fatalf("reply --draft: %v", err)
			}
			result := cli.decodeObject(t)
			if result["status"] != "saved" {
				t.Fatalf("result = %v, want saved", result)
			}
			uid := uint32(result["uid"].(float64))
			client, _, err := helpers.ConnectIMAP(cli.g.Ctx, cli.g.Config, cli.g.Account, cli.g.Logger)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			draft, err := client.FetchMessage(cli.g.Ctx, "Drafts", uid, true)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(draft.Flags, "\\Draft") {
				t.Errorf("flags = %v, want Draft", draft.Flags)
			}
			if draft.InReplyTo != "parent@example.com" || !slices.Equal(draft.References, []string{"root@example.com", "middle@example.com", "parent@example.com"}) {
				t.Errorf("reply headers = %q / %v", draft.InReplyTo, draft.References)
			}
			if draft.Subject != "Re: Project" {
				t.Errorf("subject = %q", draft.Subject)
			}
			wantTo := []string{"list@example.com"}
			if replyAll {
				wantTo = append(wantTo, "bob@example.com")
			}
			var gotTo []string
			for _, a := range draft.To {
				gotTo = append(gotTo, a.Address)
			}
			if !slices.Equal(gotTo, wantTo) {
				t.Errorf("To = %v, want %v", gotTo, wantTo)
			}
			if replyAll {
				if len(draft.Cc) != 1 || draft.Cc[0].Address != "carol@example.com" {
					t.Errorf("Cc = %v", draft.Cc)
				}
				if draft.From.Address != "alias@example.com" {
					t.Errorf("From = %v", draft.From)
				}
				if strings.TrimSpace(draft.TextBody) != "Reply text" || !strings.Contains(draft.HTMLBody, "<p>Reply text</p>") || strings.Contains(draft.HTMLBody, "Original text") {
					t.Errorf("unquoted bodies = %q / %q", draft.TextBody, draft.HTMLBody)
				}
			} else {
				if len(draft.Cc) != 0 {
					t.Errorf("unexpected Cc: %v", draft.Cc)
				}
				if !strings.Contains(draft.TextBody, "Reply text") || !strings.Contains(draft.TextBody, "> Original text") {
					t.Errorf("quoted body = %q", draft.TextBody)
				}
			}
		})
	}
}

func TestReply_DraftMissingOriginal(t *testing.T) {
	cli := newTestCLI(t)
	cli.seed(t, "INBOX", "Existing")
	if err := Reply(cli.g, []string{"--draft", "--body", "Reply", "9999"}); !errors.Is(err, mail.ErrNotFound) {
		t.Errorf("error = %v, want ErrNotFound", err)
	}
	if cli.out.Len() != 0 {
		t.Errorf("unexpected success output: %s", cli.out.String())
	}
}

func TestReply_DraftRejectsNoSave(t *testing.T) {
	cli := newTestCLI(t)
	err := Reply(cli.g, []string{"--draft", "--no-save", "--body", "Reply", "1"})
	if err == nil || !strings.HasPrefix(err.Error(), "usage:") {
		t.Errorf("error = %v, want usage error", err)
	}
}

func TestDraft_UpdatePreservesReplyHeaders(t *testing.T) {
	cli := newTestCLI(t)
	original := cli.seedRaw(t, "INBOX", "From: alice@example.com\r\nTo: "+testAddress+
		"\r\nSubject: Project\r\nMessage-ID: <parent@example.com>\r\nReferences: <root@example.com>\r\n\r\nOriginal\r\n")
	if err := Reply(cli.g, []string{"--draft", "--no-quote", "--body", "First reply", fmt.Sprint(original)}); err != nil {
		t.Fatal(err)
	}
	old := uint32(cli.decodeObject(t)["uid"].(float64))
	cli.out.Reset()
	if err := Draft(cli.g, []string{"update", "--to", "alice@example.com", "--subject", "Re: Project", "--body", "Revised reply", fmt.Sprint(old)}); err != nil {
		t.Fatal(err)
	}
	uid := uint32(cli.decodeObject(t)["uid"].(float64))
	client, _, err := helpers.ConnectIMAP(cli.g.Ctx, cli.g.Config, cli.g.Account, cli.g.Logger)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	draft, err := client.FetchMessage(cli.g.Ctx, "Drafts", uid, true)
	if err != nil {
		t.Fatal(err)
	}
	if draft.InReplyTo != "parent@example.com" || !slices.Equal(draft.References, []string{"root@example.com", "parent@example.com"}) {
		t.Errorf("reply headers lost: %q / %v", draft.InReplyTo, draft.References)
	}
	if strings.TrimSpace(draft.TextBody) != "Revised reply" {
		t.Errorf("body = %q", draft.TextBody)
	}
	if _, err := client.FetchMessage(cli.g.Ctx, "Drafts", old, true); !errors.Is(err, mail.ErrNotFound) {
		t.Errorf("old draft error = %v, want ErrNotFound", err)
	}
}
