package mail

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lgforsberg/bifrost/internal/testimap"
)

func pendingDraft(t *testing.T, client *IMAPClient, subject string) uint32 {
	t.Helper()
	uid, err := SaveDraft(context.Background(), client, testSendOptions(subject), KeywordPendingApproval)
	if err != nil {
		t.Fatalf("SaveDraft: %v", err)
	}
	if uid == 0 {
		t.Fatal("SaveDraft reported no UID")
	}
	return uid
}

// A draft saved for approval carries the keyword, as read from the server
// rather than as asked for.
func TestSaveDraft_KeywordIsOnTheSavedDraft(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	uid := pendingDraft(t, client, "Needs a look")
	if flags := flagsOf(t, client, "Drafts", uid); !HasKeyword(flags, KeywordPendingApproval) {
		t.Errorf("flags = %v, want %s among them", flags, KeywordPendingApproval)
	}
}

// Some servers accept a message and leave out keywords they do not store.
// A draft that was meant to wait for approval and does not say so is worse
// than no draft: nothing holds it back. Saving fails, and the unmarked copy
// is removed.
func TestSaveDraft_FailsWhenTheServerDropsTheKeyword(t *testing.T) {
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{DropKeywords: true})
	ctx := context.Background()

	_, err := SaveDraft(ctx, client, testSendOptions("Needs a look"), KeywordPendingApproval)
	if err == nil {
		t.Fatal("SaveDraft succeeded although the server dropped the keyword")
	}
	if !errors.Is(err, ErrKeywordNotStored) {
		t.Errorf("error %v should wrap ErrKeywordNotStored", err)
	}
	if !strings.Contains(err.Error(), KeywordPendingApproval) {
		t.Errorf("error %q should name the keyword", err)
	}

	left, listErr := client.ListEnvelopes(ctx, "Drafts", 10, 0)
	if listErr != nil {
		t.Fatalf("ListEnvelopes: %v", listErr)
	}
	if len(left) != 0 {
		t.Errorf("Drafts holds %d messages, want the unmarked draft removed", len(left))
	}
}

// The same server takes a draft with no keywords as before.
func TestSaveDraft_NoKeywordsNothingToConfirm(t *testing.T) {
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{DropKeywords: true})
	uid, err := SaveDraft(context.Background(), client, testSendOptions("Plain"))
	if err != nil || uid == 0 {
		t.Fatalf("SaveDraft = %d, %v", uid, err)
	}
}

// A draft that could not be found again cannot be shown to carry the
// keyword, and is not reported as waiting for approval.
func TestSaveDraft_KeywordUnconfirmedWithoutAUID(t *testing.T) {
	client, _ := newTestIMAPClientWithHooks(t, AccountConfig{}, testimap.Hooks{
		OmitAppendUID: true,
		RefuseSearch:  true,
	})
	uid, err := SaveDraft(context.Background(), client, testSendOptions("Needs a look"), KeywordPendingApproval)
	if !errors.Is(err, ErrKeywordNotStored) {
		t.Fatalf("SaveDraft = %d, %v; want an error wrapping ErrKeywordNotStored", uid, err)
	}
	if !strings.Contains(err.Error(), "was saved") {
		t.Errorf("error %q should say the draft is there", err)
	}
}

// The library holds a pending draft back itself, so a caller cannot send one
// by forgetting to look.
func TestSendDraft_RefusesAPendingDraft(t *testing.T) {
	smtpSrv := newTestSMTPServer(t, smtpFailures{})
	client, _ := newTestIMAPClient(t, AccountConfig{})
	uid := pendingDraft(t, client, "Needs a look")

	_, err := SendDraft(context.Background(), smtpAccount(smtpSrv), client, uid, discardLogger())
	if !errors.Is(err, ErrPendingApproval) {
		t.Fatalf("SendDraft error = %v, want ErrPendingApproval", err)
	}

	smtpSrv.mu.Lock()
	delivered := smtpSrv.data
	smtpSrv.mu.Unlock()
	if delivered != nil {
		t.Error("something was delivered")
	}
	if left := existing(t, client, "Drafts", uid); len(left) != 1 {
		t.Error("the draft is gone")
	}
}

// Force is the caller saying that approval has been given, or is not needed.
func TestSendDraftWithOptions_ForceSendsAPendingDraft(t *testing.T) {
	smtpSrv := newTestSMTPServer(t, smtpFailures{})
	client, _ := newTestIMAPClient(t, AccountConfig{})
	uid := pendingDraft(t, client, "Approved")

	_, err := SendDraftWithOptions(context.Background(), smtpAccount(smtpSrv), client, uid,
		SendDraftOptions{SaveToSent: true, Force: true}, discardLogger())
	if err != nil {
		t.Fatalf("SendDraftWithOptions: %v", err)
	}

	smtpSrv.mu.Lock()
	delivered := string(smtpSrv.data)
	smtpSrv.mu.Unlock()
	if !strings.Contains(delivered, "Subject: Approved") {
		t.Errorf("delivered:\n%s", delivered)
	}
	if left := existing(t, client, "Drafts", uid); len(left) != 0 {
		t.Error("the draft is still there")
	}
}
