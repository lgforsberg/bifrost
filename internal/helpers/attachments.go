package helpers

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/lgforsberg/bifrost/mail"
)

// SavedAttachment says where one attachment was written. The file name can
// differ from the one the sender gave: it is reduced to a bare name, and
// suffixed if that name was already in use.
type SavedAttachment struct {
	Filename string `json:"filename"`
	Path     string `json:"path"`
}

// maxNameAttempts bounds the search for a free file name. Reaching it means
// the directory is being filled faster than names can be tried, or holds
// thousands of files sharing one name, and either is a reason to stop.
const maxNameAttempts = 10000

// SaveAttachments writes each attachment into dir, deriving a safe file name
// from the sender-supplied one, and reports where each one went, in order.
// The directory is created if needed.
//
// Nothing already in dir is written to. Each file is created exclusively, so
// a name that is taken, whether by a file, a directory or a link to somewhere
// else, is stepped past with a numeric suffix.
func SaveAttachments(dir string, attachments []mail.Attachment) ([]SavedAttachment, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("creating attachment directory: %w", err)
	}

	saved := make([]SavedAttachment, 0, len(attachments))
	for i, att := range attachments {
		name := safeAttachmentName(att.Filename, fmt.Sprintf("attachment-%d.bin", i))
		if filepath.Dir(filepath.Join(dir, name)) != filepath.Clean(dir) {
			return saved, fmt.Errorf("attachment %q would be written outside %s", att.Filename, dir)
		}

		dest, err := writeNewFile(dir, name, att.Data)
		if err != nil {
			return saved, fmt.Errorf("saving attachment %s: %w", name, err)
		}
		saved = append(saved, SavedAttachment{Filename: att.Filename, Path: dest})
	}
	return saved, nil
}

// writeNewFile creates a file in dir that did not exist before and writes
// data to it, trying name first and then name with a suffix. It returns the
// path it wrote.
func writeNewFile(dir, name string, data []byte) (string, error) {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)

	candidate := name
	for attempt := 1; attempt <= maxNameAttempts; attempt++ {
		dest := filepath.Join(dir, candidate)

		// O_EXCL is what makes this safe rather than merely polite: the
		// create fails if anything is at the path, and with O_CREATE it does
		// not follow a link there, so the check and the create cannot be
		// separated by someone else.
		f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			candidate = fmt.Sprintf("%s-%d%s", base, attempt, ext)
			continue
		}
		if err != nil {
			return "", err
		}

		_, err = f.Write(data)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			// The file is ours, created a moment ago, so removing the
			// partial copy cannot take anything of the caller's with it.
			_ = os.Remove(dest)
			return "", err
		}
		return dest, nil
	}
	return "", fmt.Errorf("no free file name after %d attempts", maxNameAttempts)
}

// safeAttachmentName reduces a sender-supplied filename to a bare file name so
// it cannot escape the directory it is written into. Both separators are
// flattened first, because a Windows-style path is a legal file name on Unix
// and would otherwise survive intact. Names carrying nothing usable, such as
// ".." or a bare separator, fall back.
func safeAttachmentName(name, fallback string) string {
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))

	switch name {
	case "", ".", "..", "/":
		return fallback
	}
	if strings.ContainsRune(name, 0) {
		return fallback
	}
	return name
}
