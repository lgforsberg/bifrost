package commands

import (
	"flag"
	"fmt"
	"strings"

	"github.com/lgforsberg/bifrost/internal/cmdutil"
	"github.com/lgforsberg/bifrost/internal/helpers"
	"github.com/lgforsberg/bifrost/internal/output"
	"github.com/lgforsberg/bifrost/mail"
)

// threadResponse is what --with-warnings prints: the messages, and what is
// known to be missing from them. Warnings is always present, so "complete"
// is an empty list a caller can test for.
type threadResponse struct {
	Messages []mail.Message `json:"messages"`
	Warnings []string       `json:"warnings"`
}

func Thread(g *cmdutil.GlobalFlags, args []string) error {
	fs := flag.NewFlagSet("thread", flag.ContinueOnError)
	foldersStr := fs.String("folders", "", "comma-separated folders to search across (default: INBOX and the account's Sent folder)")
	withData := fs.Bool("with-attachment-data", false, "include attachment bytes in JSON output")
	noAttachments := fs.Bool("no-attachments", false, "exclude attachment data (now the default)")
	withWarnings := fs.Bool("with-warnings", false, "JSON: an object with the messages and what may be missing from them")
	args = helpers.ReorderArgs(args, map[string]bool{
		"no-attachments":       true,
		"with-attachment-data": true,
		"with-warnings":        true,
	})
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("usage: %w", err)
	}

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: thread <uid>")
	}

	uids, err := helpers.ParseUIDs(fs.Args()[:1])
	if err != nil {
		return err
	}
	uid := uids[0]

	// Left empty when --folders was not given, which tells the library to
	// use its defaults and not to complain if this account lacks one of
	// them. A folder that was asked for by name and cannot be searched is a
	// different matter, and is reported.
	var folders []string
	for _, f := range strings.Split(*foldersStr, ",") {
		if f = strings.TrimSpace(f); f != "" {
			folders = append(folders, f)
		}
	}

	client, _, err := helpers.ConnectIMAP(g.Ctx, g.Config, g.Account, g.Logger)
	if err != nil {
		return err
	}
	defer client.Close()

	// Attachment bytes are excluded by default, as in read, and more so
	// here: a thread multiplies every attachment by the number of messages
	// carrying it. They are let go of as each message is read.
	thread, err := client.FetchThreadWithOptions(g.Ctx, folders, uid, mail.ThreadOptions{
		DropAttachmentData: !*withData || *noAttachments,
	})
	if err != nil {
		return err
	}
	messages := thread.Messages

	// On stderr in both modes, like every other warning, so that a caller
	// reading the array still has a way to know it may be short.
	for _, w := range thread.Warnings {
		fmt.Fprintf(g.Err(), "warning: thread may be incomplete: %s\n", output.Line(w))
	}

	if g.JSON {
		if *withWarnings {
			if thread.Warnings == nil {
				thread.Warnings = []string{}
			}
			return output.PrintJSON(g.Out(), threadResponse{Messages: messages, Warnings: thread.Warnings})
		}
		return output.PrintJSON(g.Out(), messages)
	}

	for i, msg := range messages {
		if i > 0 {
			fmt.Fprintln(g.Out(), "---")
		}
		for _, w := range msg.Warnings {
			fmt.Fprintf(g.Err(), "warning: uid %d: %s\n", msg.UID, output.Line(w))
		}
		fmt.Fprintf(g.Out(), "UID:     %d\n", msg.UID)
		if msg.Folder != "" {
			fmt.Fprintf(g.Out(), "Folder:  %s\n", output.Line(msg.Folder))
		}
		fmt.Fprintf(g.Out(), "From:    %s\n", output.Line(msg.From.String()))
		fmt.Fprintf(g.Out(), "Date:    %s\n", msg.Date.Format("Mon, 02 Jan 2006 15:04:05 -0700"))
		fmt.Fprintf(g.Out(), "Subject: %s\n\n", output.Line(msg.Subject))
		fmt.Fprintln(g.Out(), output.Text(msg.TextBody))
	}
	return nil
}
