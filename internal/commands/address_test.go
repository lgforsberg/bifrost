package commands

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lgforsberg/bifrost/mail"
)

func TestParseAddressFlags(t *testing.T) {
	tests := map[string]struct {
		values []string
		want   []mail.Address
	}{
		"bare address": {
			values: []string{"bob@example.com"},
			want:   []mail.Address{{Address: "bob@example.com"}},
		},
		"name and address": {
			values: []string{"Bob Builder <bob@example.com>"},
			want:   []mail.Address{{Name: "Bob Builder", Address: "bob@example.com"}},
		},
		"quoted name with a comma": {
			values: []string{`"Builder, Bob" <bob@example.com>`},
			want:   []mail.Address{{Name: "Builder, Bob", Address: "bob@example.com"}},
		},
		"comma-separated list": {
			values: []string{"a@example.com, Carol <c@example.com>"},
			want:   []mail.Address{{Address: "a@example.com"}, {Name: "Carol", Address: "c@example.com"}},
		},
		"repeated flag": {
			values: []string{"a@example.com", "b@example.com"},
			want:   []mail.Address{{Address: "a@example.com"}, {Address: "b@example.com"}},
		},
		"plus tag": {
			values: []string{"user+tag@example.com"},
			want:   []mail.Address{{Address: "user+tag@example.com"}},
		},
		"surrounding space": {
			values: []string{"  bob@example.com "},
			want:   []mail.Address{{Address: "bob@example.com"}},
		},
		"none": {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := parseAddressFlags("to", tc.values)
			if err != nil {
				t.Fatalf("parseAddressFlags(%q): %v", tc.values, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("address %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestParseAddressFlags_RefusesWhatIsNotAnAddress(t *testing.T) {
	for _, value := range []string{
		"",
		"   ",
		"bob",
		"bob@",
		"@example.com",
		"Bob <bob>",
		"bob@example.com, nonsense",
		"bob@example.com\r\nBcc: eve@example.com",
		"bob@exam ple.com",
	} {
		got, err := parseAddressFlags("cc", []string{value})
		if err == nil {
			t.Errorf("%q was taken as %v", value, got)
			continue
		}
		if !strings.HasPrefix(err.Error(), "usage:") {
			t.Errorf("%q: error %q is not a usage error", value, err)
		}
		if !strings.Contains(err.Error(), "--cc") {
			t.Errorf("%q: error %q does not name the flag", value, err)
		}
	}
}

// A draft has no delivery to catch a bad address: before this it was saved
// with a To header that read back as nobody.
func TestDraftSave_ReadsNamesAndLists(t *testing.T) {
	cli := newTestCLI(t)

	if err := Draft(cli.g, []string{"save",
		"--to", "Bob Builder <bob@example.com>",
		"--cc", "a@example.com, c@example.com",
		"--subject", "Hello", "--body", "Text"}); err != nil {
		t.Fatalf("draft save: %v", err)
	}
	cli.out.Reset()
	if err := Draft(cli.g, []string{"list"}); err != nil {
		t.Fatalf("draft list: %v", err)
	}
	drafts := cli.decodeArray(t)
	if len(drafts) != 1 {
		t.Fatalf("Drafts holds %d messages", len(drafts))
	}
	to, _ := drafts[0]["to"].([]any)
	if len(to) != 1 {
		t.Fatalf("to = %v, want one recipient", drafts[0]["to"])
	}
	if bob := to[0].(map[string]any); bob["address"] != "bob@example.com" || bob["name"] != "Bob Builder" {
		t.Errorf("to = %v", bob)
	}
	if cc, _ := drafts[0]["cc"].([]any); len(cc) != 2 {
		t.Errorf("cc = %v, want two recipients", cc)
	}
}

// What is wrong with the command is said before anything is done about it.
func TestAddressFlags_AreUsageErrors(t *testing.T) {
	cli := newTestCLI(t)
	uid := cli.seed(t, "INBOX", "Original")[0]
	id := fmt.Sprint(uid)

	commands := map[string]func() error{
		"send --to": func() error {
			return Send(cli.g, []string{"--to", "Bob <bob", "--subject", "S", "--body", "B"})
		},
		"send --cc": func() error {
			return Send(cli.g, []string{"--to", "bob@example.com", "--cc", "nobody", "--subject", "S", "--body", "B"})
		},
		"send --from": func() error {
			return Send(cli.g, []string{"--to", "bob@example.com", "--from", "not an address", "--subject", "S", "--body", "B"})
		},
		"reply --from": func() error {
			return Reply(cli.g, []string{"--from", "nobody", "--body", "B", id})
		},
		"forward --to": func() error {
			return Forward(cli.g, []string{"--to", "a@example.com b@example.com", "--body", "B", id})
		},
		"forward --from": func() error {
			return Forward(cli.g, []string{"--to", "bob@example.com", "--from", "nobody", "--body", "B", id})
		},
		"draft save --bcc": func() error {
			return Draft(cli.g, []string{"save", "--to", "bob@example.com", "--bcc", "nobody", "--subject", "S", "--body", "B"})
		},
		"draft save --from": func() error {
			return Draft(cli.g, []string{"save", "--to", "bob@example.com", "--from", "nobody", "--subject", "S", "--body", "B"})
		},
	}
	for name, run := range commands {
		err := run()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.HasPrefix(err.Error(), "usage:") {
			t.Errorf("%s: error %q is not a usage error", name, err)
		}
	}

	// Nothing was saved, so there is not even a Drafts folder yet.
	cli.out.Reset()
	if err := Draft(cli.g, []string{"list"}); !errors.Is(err, mail.ErrNotFound) {
		t.Errorf("draft list = %v with %s; want no Drafts folder at all", err, cli.out.String())
	}
}

// --from may carry a display name, and is otherwise the address alone.
func TestDraftSave_FromOverride(t *testing.T) {
	cli := newTestCLI(t)
	if err := Draft(cli.g, []string{"save", "--to", "bob@example.com",
		"--from", "Team Inbox <user+team@example.com>", "--subject", "S", "--body", "B"}); err != nil {
		t.Fatalf("draft save: %v", err)
	}
	cli.out.Reset()
	if err := Draft(cli.g, []string{"list"}); err != nil {
		t.Fatalf("draft list: %v", err)
	}
	from := cli.decodeArray(t)[0]["from"].(map[string]any)
	if from["address"] != "user+team@example.com" || from["name"] != "Team Inbox" {
		t.Errorf("from = %v", from)
	}
}
