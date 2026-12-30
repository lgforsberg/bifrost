package commands

import (
	"flag"
	"fmt"

	"github.com/lgforsberg/bifrost/internal/cmdutil"
	"github.com/lgforsberg/bifrost/internal/helpers"
	"github.com/lgforsberg/bifrost/internal/output"
	"github.com/lgforsberg/bifrost/mail"
)

func Read(g *cmdutil.GlobalFlags, args []string) error {
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	folder := fs.String("folder", "INBOX", "folder")
	peek := fs.Bool("peek", false, "don't mark message as read")
	raw := fs.Bool("raw", false, "write the RFC 822 source instead of the parsed message")
	withData := fs.Bool("with-attachment-data", false, "include attachment bytes in JSON output")
	noAttachments := fs.Bool("no-attachments", false, "exclude attachment data (now the default)")
	saveAttachments := fs.String("save-attachments", "", "save attachments to directory")
	args = helpers.ReorderArgs(args, map[string]bool{
		"peek":                 true,
		"raw":                  true,
		"no-attachments":       true,
		"with-attachment-data": true,
	})
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("usage: %w", err)
	}

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: read <uid>")
	}

	uids, err := helpers.ParseUIDs(fs.Args()[:1])
	if err != nil {
		return err
	}
	uid := uids[0]

	// --raw never parses, so it can never find an attachment to write. Saying
	// so beats accepting the flag and quietly leaving the directory empty.
	if *raw && *saveAttachments != "" {
		return fmt.Errorf("usage: --raw does not parse the message, so --save-attachments has nothing to save")
	}

	usePeek := *peek || g.Config.Defaults.PeekOnRead

	client, _, err := helpers.ConnectIMAP(g.Ctx, g.Config, g.Account, g.Logger)
	if err != nil {
		return err
	}
	defer client.Close()

	if *raw {
		return readRaw(g, client, *folder, uid, usePeek)
	}

	msg, err := client.FetchMessage(g.Ctx, *folder, uid, usePeek)
	if err != nil {
		return err
	}

	var saved []helpers.SavedAttachment
	if *saveAttachments != "" {
		saved, err = helpers.SaveAttachments(*saveAttachments, msg.Attachments)
		if err != nil {
			return err
		}
	}

	// Attachment bytes are left out unless asked for: base64 makes a single PDF
	// larger than the message carrying it, which is a poor trade for a reader
	// that mostly wants to know an attachment is there. Filename, type and size
	// still come through, and --save-attachments writes the bytes to disk.
	if !*withData || *noAttachments {
		for i := range msg.Attachments {
			msg.Attachments[i].Data = nil
		}
	}

	if g.JSON {
		if len(saved) == 0 {
			return output.PrintJSON(g.Out(), msg)
		}
		return output.PrintJSON(g.Out(), readResponse{Message: msg, SavedAttachments: saved})
	}

	// Anything the parser could not read cleanly, before the body it affects.
	// On stderr like every other warning, so a piped body stays a body.
	for _, w := range msg.Warnings {
		fmt.Fprintf(g.Err(), "warning: %s\n", output.Line(w))
	}

	// From here on nearly everything printed was written by the sender, and
	// is going to a terminal. See output.Line.
	fmt.Fprintf(g.Out(), "UID:     %d\n", msg.UID)
	fmt.Fprintf(g.Out(), "From:    %s\n", output.Line(msg.From.String()))
	if len(msg.ReplyTo) > 0 {
		fmt.Fprintf(g.Out(), "Reply-To: %s\n", output.Line(formatAddresses(msg.ReplyTo)))
	}
	fmt.Fprintf(g.Out(), "To:      %s\n", output.Line(formatAddresses(msg.To)))
	if len(msg.Cc) > 0 {
		fmt.Fprintf(g.Out(), "Cc:      %s\n", output.Line(formatAddresses(msg.Cc)))
	}
	// Only ever set on a draft or a Sent copy, where the sender needs to see
	// who was blind-copied.
	if len(msg.Bcc) > 0 {
		fmt.Fprintf(g.Out(), "Bcc:     %s\n", output.Line(formatAddresses(msg.Bcc)))
	}
	fmt.Fprintf(g.Out(), "Date:    %s\n", msg.Date.Format("Mon, 02 Jan 2006 15:04:05 -0700"))
	fmt.Fprintf(g.Out(), "Subject: %s\n", output.Line(msg.Subject))
	if len(msg.Attachments) > 0 {
		fmt.Fprintf(g.Out(), "Attachments: ")
		for i, att := range msg.Attachments {
			if i > 0 {
				fmt.Fprint(g.Out(), ", ")
			}
			fmt.Fprintf(g.Out(), "%s (%s, %d bytes)", output.Line(att.Filename), output.Line(att.ContentType), att.Size)
		}
		fmt.Fprintln(g.Out())
	}
	for _, s := range saved {
		fmt.Fprintf(g.Out(), "Saved:   %s\n", output.Line(s.Path))
	}
	fmt.Fprintln(g.Out())
	fmt.Fprintln(g.Out(), output.Text(msg.TextBody))
	return nil
}

// readResponse is the message plus where --save-attachments put its files.
// The names on disk are worth reporting because they are not always the ones
// in the message: a sender's path is reduced to a bare name, and a name
// already in use in the directory gets a suffix.
type readResponse struct {
	*mail.Message
	SavedAttachments []helpers.SavedAttachment `json:"savedAttachments"`
}

// rawResponse carries the message source in JSON mode. Raw is []byte so it
// marshals to base64, the same as attachment bytes: RFC 822 source is not
// required to be valid UTF-8, and a JSON string would silently replace
// whatever is not.
type rawResponse struct {
	UID    uint32 `json:"uid"`
	Folder string `json:"folder"`
	Size   int    `json:"size"`
	Raw    []byte `json:"raw"`
}

// readRaw writes the message exactly as the server holds it. In table mode
// that means the bytes and nothing else, so `read --raw 42 > msg.eml` gives a
// file other mail software will open.
func readRaw(g *cmdutil.GlobalFlags, client *mail.IMAPClient, folder string, uid uint32, peek bool) error {
	source, err := client.FetchRaw(g.Ctx, folder, uid, peek)
	if err != nil {
		return err
	}

	if g.JSON {
		return output.PrintJSON(g.Out(), rawResponse{
			UID:    uid,
			Folder: folder,
			Size:   len(source),
			Raw:    source,
		})
	}

	_, err = g.Out().Write(source)
	return err
}

func formatAddresses(addrs []mail.Address) string {
	parts := make([]string, len(addrs))
	for i, a := range addrs {
		parts[i] = a.String()
	}
	result := ""
	for i, p := range parts {
		if i > 0 {
			result += ", "
		}
		result += p
	}
	return result
}
