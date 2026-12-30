package mail

import (
	"context"
	"encoding/json"
	"testing"
)

// A UID names a message only inside one mailbox, so a fetched message has to
// say which mailbox that is: to Go code reading msg.Folder, and to whoever
// keeps the JSON.
func TestFetchMessage_SaysWhichFolderItIsIn(t *testing.T) {
	client, _ := newTestIMAPClient(t, AccountConfig{})
	ctx := context.Background()

	if err := client.CreateFolder(ctx, "Archive"); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	uid := appendTestMessage(t, client, "Archive", "Filed away")

	msg, err := client.FetchMessage(ctx, "Archive", uid, true)
	if err != nil {
		t.Fatalf("FetchMessage: %v", err)
	}
	if msg.Folder != "Archive" {
		t.Errorf("msg.Folder = %q, want Archive", msg.Folder)
	}
	if msg.Envelope.Folder != "Archive" {
		t.Errorf("msg.Envelope.Folder = %q, want Archive", msg.Envelope.Folder)
	}

	encoded, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		UID    uint32 `json:"uid"`
		Folder string `json:"folder"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Folder != "Archive" || decoded.UID != uid {
		t.Errorf("JSON says uid %d in %q, want uid %d in Archive", decoded.UID, decoded.Folder, uid)
	}

	var back Message
	if err := json.Unmarshal(encoded, &back); err != nil {
		t.Fatal(err)
	}
	if back.Folder != "Archive" {
		t.Errorf("after a JSON round trip msg.Folder = %q, want Archive", back.Folder)
	}
}
