// Package testimap starts an in-process IMAP server for tests, in the spirit
// of net/http/httptest. It depends on nothing else in this module, so both the
// mail package and the command layer can use it without an import cycle.
package testimap

import (
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"slices"
)

// Hooks make the memory server do things it has no way to express on its
// own, all of which real servers do.
type Hooks struct {
	// Listing replaces what LIST reports. imapmemserver never sets
	// special-use attributes, so this is the only way to hand a client a
	// mailbox that says what it is for. Mailboxes still have to exist for
	// anything beyond resolving a name.
	Listing []imap.ListData

	// RefuseDelete fails STORE +\Deleted, which is how a mailbox nobody may
	// delete from behaves. Only that flag is refused, so appending and
	// reading still work.
	RefuseDelete bool

	// Caps replaces the capabilities the server announces, for standing in
	// for a server without MOVE or UIDPLUS. Nil keeps IMAP4rev1 and
	// IMAP4rev2, and IMAP4rev2 implies both. A command whose extension is
	// not announced is refused, as such a server would.
	Caps imap.CapSet

	// RefuseCopy fails COPY and MOVE the way a full or missing destination
	// does.
	RefuseCopy bool

	// OmitAppendUID makes APPEND succeed without saying which UID the
	// message got, which is what a server without UIDPLUS does.
	OmitAppendUID bool

	// RefuseSearch fails every SEARCH, for the client that has to cope
	// with not being able to look a message up.
	RefuseSearch bool

	// AppendLimit, when not zero, is the largest message APPEND accepts. A
	// larger one is refused before the server asks for its bytes.
	AppendLimit uint32

	// RefuseList, when set and returning true, fails LIST. A test flips it
	// part way through to stand in for a server that answered a moment ago
	// and now does not.
	RefuseList func() bool

	// DropKeywords makes APPEND store a message without the keywords it
	// was given, keeping only the system flags. A server that does not
	// allow new keywords does this, and says the append went well.
	DropKeywords bool

	// OnSelect, when set, is called with the mailbox each SELECT names,
	// before the server acts on it. An error it returns is the server's
	// answer. It runs on the server's goroutine, so blocking in it holds the
	// connection's commands up the way a slow server does.
	OnSelect func(mailbox string) error

	// OnSearch is the same for SEARCH, and is given the mailbox that is
	// selected at the time.
	OnSearch func(mailbox string) error

	// Namespace, when set, replaces the answer to NAMESPACE, for standing
	// in for a server that keeps a person's folders under a prefix such as
	// "INBOX." and refuses, or misplaces, anything created beside it.
	Namespace *imap.NamespaceData

	// Trace, when set, is told the name of each command that can change or
	// remove mail as the session receives it: "COPY", "MOVE", "STORE
	// \Deleted", "EXPUNGE" or "UID EXPUNGE". It runs on the server's
	// goroutine.
	Trace func(command string)
}

// Server is a running IMAP server and the user account on it.
type Server struct {
	Host string
	Port int
	User *imapmemserver.User
}

// Start brings up a server holding one user with an empty INBOX, and stops it
// when the test finishes. The server speaks IMAP4rev2, which is what brings
// MOVE and UIDPLUS.
func Start(t *testing.T, username, password string, hooks Hooks) *Server {
	t.Helper()

	user := imapmemserver.NewUser(username, password)
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatalf("creating INBOX: %v", err)
	}

	caps := hooks.Caps
	if caps == nil {
		caps = imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapIMAP4rev2: {}}
	}
	hooks.Caps = caps

	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return &hookedSession{
				UserSession: imapmemserver.NewUserSession(user),
				hooks:       hooks,
			}, nil, nil
		},
		Caps:         caps,
		InsecureAuth: true,
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("splitting listener address: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parsing port: %v", err)
	}

	return &Server{Host: host, Port: port, User: user}
}

// hookedSession is the embedding imapmemserver documents: everything is
// promoted from UserSession, including MOVE, and the hooks override the
// commands they are about.
type hookedSession struct {
	*imapmemserver.UserSession
	hooks Hooks

	// selected is the mailbox the last successful SELECT named.
	selected string
}

var _ imapserver.SessionIMAP4rev2 = (*hookedSession)(nil)

func (s *hookedSession) List(w *imapserver.ListWriter, ref string, patterns []string, options *imap.ListOptions) error {
	if s.hooks.RefuseList != nil && s.hooks.RefuseList() {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Temporary failure, try again"}
	}
	if s.hooks.Listing == nil {
		return s.UserSession.List(w, ref, patterns, options)
	}
	for i := range s.hooks.Listing {
		if err := w.WriteList(&s.hooks.Listing[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *hookedSession) Namespace() (*imap.NamespaceData, error) {
	if s.hooks.Namespace != nil {
		return s.hooks.Namespace, nil
	}
	return s.UserSession.Namespace()
}

func (s *hookedSession) trace(command string) {
	if s.hooks.Trace != nil {
		s.hooks.Trace(command)
	}
}

func unsupported(command string) error {
	return &imap.Error{
		Type: imap.StatusResponseTypeBad,
		Text: command + " is not supported",
	}
}

func (s *hookedSession) Copy(numSet imap.NumSet, dest string) (*imap.CopyData, error) {
	s.trace("COPY")
	if s.hooks.RefuseCopy {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Quota exceeded"}
	}
	return s.UserSession.Copy(numSet, dest)
}

func (s *hookedSession) Move(w *imapserver.MoveWriter, numSet imap.NumSet, dest string) error {
	s.trace("MOVE")
	if !s.hooks.Caps.Has(imap.CapMove) {
		return unsupported("MOVE")
	}
	if s.hooks.RefuseCopy {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Quota exceeded"}
	}
	return s.UserSession.Move(w, numSet, dest)
}

func (s *hookedSession) Expunge(w *imapserver.ExpungeWriter, uids *imap.UIDSet) error {
	if uids == nil {
		s.trace("EXPUNGE")
		return s.UserSession.Expunge(w, uids)
	}
	s.trace("UID EXPUNGE")
	if !s.hooks.Caps.Has(imap.CapUIDPlus) {
		return unsupported("UID EXPUNGE")
	}
	return s.UserSession.Expunge(w, uids)
}

func (s *hookedSession) Append(mailbox string, r imap.LiteralReader, options *imap.AppendOptions) (*imap.AppendData, error) {
	if s.hooks.DropKeywords && options != nil {
		kept := *options
		kept.Flags = slices.DeleteFunc(slices.Clone(options.Flags), func(f imap.Flag) bool {
			return !strings.HasPrefix(string(f), "\\")
		})
		options = &kept
	}
	data, err := s.UserSession.Append(mailbox, r, options)
	if err == nil && s.hooks.OmitAppendUID {
		return nil, nil
	}
	return data, err
}

func (s *hookedSession) Select(name string, options *imap.SelectOptions) (*imap.SelectData, error) {
	if s.hooks.OnSelect != nil {
		if err := s.hooks.OnSelect(name); err != nil {
			return nil, err
		}
	}
	data, err := s.UserSession.Select(name, options)
	if err == nil {
		s.selected = name
	}
	return data, err
}

func (s *hookedSession) Search(kind imapserver.NumKind, criteria *imap.SearchCriteria, options *imap.SearchOptions) (*imap.SearchData, error) {
	if s.hooks.RefuseSearch {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Search is not available"}
	}
	if s.hooks.OnSearch != nil {
		if err := s.hooks.OnSearch(s.selected); err != nil {
			return nil, err
		}
	}
	return s.UserSession.Search(kind, criteria, options)
}

// AppendLimit makes the session an imapserver.SessionAppendLimit. Without the
// hook it is the server's own default.
func (s *hookedSession) AppendLimit() uint32 {
	if s.hooks.AppendLimit != 0 {
		return s.hooks.AppendLimit
	}
	return 100 * 1024 * 1024
}

func (s *hookedSession) Store(w *imapserver.FetchWriter, numSet imap.NumSet, flags *imap.StoreFlags, options *imap.StoreOptions) error {
	if flags != nil && slices.Contains(flags.Flags, imap.FlagDeleted) {
		s.trace("STORE \\Deleted")
	}
	if s.hooks.RefuseDelete && flags != nil && slices.Contains(flags.Flags, imap.FlagDeleted) {
		return &imap.Error{
			Type: imap.StatusResponseTypeNo,
			Text: "Permission denied",
		}
	}
	return s.UserSession.Store(w, numSet, flags, options)
}
