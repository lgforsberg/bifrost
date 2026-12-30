package mail

import (
	"context"
	"slices"
	"testing"
)

// datedMessage is a message whose Date header says the given day of June
// 2026, whatever order it reaches the mailbox in.
func datedMessage(subject string, day int) string {
	return "From: alice@example.com\r\nTo: " + testIMAPUser + "\r\nSubject: " + subject + "\r\n" +
		"Date: " + twoDigits(day) + " Jun 2026 12:00:00 +0000\r\n\r\nBody of " + subject + "\r\n"
}

func twoDigits(n int) string {
	return string([]byte{byte('0' + n/10), byte('0' + n%10)})
}

// A mailbox does not hold mail in the order it was written: an import, a
// move or a slow relay gives an old message a new UID. Search promises the
// newest matches, by date, and has to mean it with and without a limit.
func TestSearch_NewestFirstByDateWhateverTheUIDs(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	// Arrival order is not date order: the newest message has the lowest
	// UID, and the highest UID belongs to one from the middle.
	appendRawTestMessage(t, client, "INBOX", datedMessage("report third", 3), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", datedMessage("report first", 1), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", datedMessage("report second", 2), []string{"\\Seen"})

	all, err := client.Search(ctx, "INBOX", SearchCriteria{Subject: "report"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if got, want := subjectsOf(all), []string{"report third", "report second", "report first"}; !slices.Equal(got, want) {
		t.Errorf("search returned %v, want %v", got, want)
	}

	// The limit is applied to that order, not to the UIDs before the dates
	// are known.
	page, err := client.SearchPage(ctx, "INBOX", SearchCriteria{Subject: "report", Limit: 1})
	if err != nil {
		t.Fatalf("SearchPage: %v", err)
	}
	if got, want := subjectsOf(page.Messages), []string{"report third"}; !slices.Equal(got, want) {
		t.Errorf("the newest match is %v, want %v", got, want)
	}
	if page.Total != 3 {
		t.Errorf("total = %d, want 3", page.Total)
	}

	two, err := client.Search(ctx, "INBOX", SearchCriteria{Subject: "report", Limit: 2})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if got, want := subjectsOf(two), []string{"report third", "report second"}; !slices.Equal(got, want) {
		t.Errorf("the two newest matches are %v, want %v", got, want)
	}
}

// One folder or several, the order is the same: newest first. A caller that
// takes the first result as the most recent must not get the oldest because
// a second folder was added to the search.
func TestSearchFoldersPage_SameOrderAsOneFolder(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()
	if err := client.CreateFolder(ctx, "Archive"); err != nil {
		t.Fatal(err)
	}

	appendRawTestMessage(t, client, "INBOX", datedMessage("report fourth", 4), []string{"\\Seen"})
	appendRawTestMessage(t, client, "INBOX", datedMessage("report first", 1), []string{"\\Seen"})
	appendRawTestMessage(t, client, "Archive", datedMessage("report second", 2), []string{"\\Seen"})
	appendRawTestMessage(t, client, "Archive", datedMessage("report fifth", 5), []string{"\\Seen"})
	appendRawTestMessage(t, client, "Archive", datedMessage("report third", 3), []string{"\\Seen"})

	merged, err := client.SearchFoldersPage(ctx, []string{"INBOX", "Archive"}, SearchCriteria{Subject: "report"})
	if err != nil {
		t.Fatalf("SearchFoldersPage: %v", err)
	}
	want := []string{"report fifth", "report fourth", "report third", "report second", "report first"}
	if got := subjectsOf(merged.Messages); !slices.Equal(got, want) {
		t.Errorf("merged search returned %v, want %v", got, want)
	}

	limited, err := client.SearchFoldersPage(ctx, []string{"INBOX", "Archive"}, SearchCriteria{Subject: "report", Limit: 2})
	if err != nil {
		t.Fatalf("SearchFoldersPage: %v", err)
	}
	if got, want := subjectsOf(limited.Messages), []string{"report fifth", "report fourth"}; !slices.Equal(got, want) {
		t.Errorf("the two newest across folders are %v, want %v", got, want)
	}
	if limited.Total != 5 {
		t.Errorf("total = %d, want 5", limited.Total)
	}

	one, err := client.SearchFoldersPage(ctx, []string{"Archive"}, SearchCriteria{Subject: "report"})
	if err != nil {
		t.Fatalf("SearchFoldersPage: %v", err)
	}
	if got, want := subjectsOf(one.Messages), []string{"report fifth", "report third", "report second"}; !slices.Equal(got, want) {
		t.Errorf("one folder returned %v, want %v", got, want)
	}
}

// Mail with no Date header is ordered by when the server received it, and
// among equals the later arrival comes first, so nothing is left to chance.
func TestSearch_UndatedMailFallsBackToArrival(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	appendTestMessage(t, client, "INBOX", "note one")
	appendTestMessage(t, client, "INBOX", "note two")
	appendTestMessage(t, client, "INBOX", "note three")

	got, err := client.Search(ctx, "INBOX", SearchCriteria{Subject: "note", Limit: 2})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if want := []string{"note three", "note two"}; !slices.Equal(subjectsOf(got), want) {
		t.Errorf("search returned %v, want %v", subjectsOf(got), want)
	}
}
