package mail

import "errors"

var (
	ErrNotFound         = errors.New("not found")
	ErrAlreadyExists    = errors.New("already exists")
	ErrAuthFailed       = errors.New("authentication failed")
	ErrConnectionFailed = errors.New("connection failed")
	ErrSendRejected     = errors.New("send rejected")
	ErrInvalidConfig    = errors.New("invalid configuration")

	// ErrUnsupported reports an operation the server has no safe way to
	// carry out, such as removing single messages without UID EXPUNGE.
	// Nothing was changed when it is returned.
	ErrUnsupported = errors.New("not supported by the server")

	// ErrInvalidUID reports a UID that cannot name a message. UIDs start at
	// 1, and 0 in a UID set is written to the server as "*", the newest
	// message in the folder, so it is refused before any command is built.
	ErrInvalidUID = errors.New("invalid UID")

	// ErrPendingApproval reports a draft that is still waiting for someone to
	// approve it. Distinct from the other failures because nothing is broken:
	// the caller is being told to get approval, or to say explicitly that it
	// is not needed.
	ErrPendingApproval = errors.New("pending approval")

	// ErrDraftIncomplete reports a draft that could not be read in full, so
	// sending it would deliver less than what was written and then remove
	// the only complete copy. Nothing was sent or changed when it is
	// returned; the draft is where it was.
	ErrDraftIncomplete = errors.New("draft could not be read in full")

	// ErrKeywordNotStored reports a draft saved with keywords that the
	// server did not keep, or that could not be shown to have been kept.
	// It matters for KeywordPendingApproval: a draft meant to wait for
	// approval that does not carry the keyword is held back by nothing.
	// The error says whether an unmarked copy was left behind.
	ErrKeywordNotStored = errors.New("the server did not keep the keyword")
)
