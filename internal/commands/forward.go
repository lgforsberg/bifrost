package commands

import (
	"flag"
	"fmt"

	"github.com/lgforsberg/bifrost/internal/cmdutil"
	"github.com/lgforsberg/bifrost/internal/helpers"
	"github.com/lgforsberg/bifrost/mail"
)

func Forward(g *cmdutil.GlobalFlags, args []string) error {
	fs := flag.NewFlagSet("forward", flag.ContinueOnError)
	var toFlag, attachFlag helpers.StringSliceFlag
	fs.Var(&toFlag, "to", "recipient (repeatable)")
	fs.Var(&attachFlag, "attach", "additional attachment (repeatable)")
	fromAddr := fs.String("from", "", "override From address (e.g. user+tag@domain)")
	bodies := helpers.RegisterBodyFlags(fs, "forwarding body")
	noSave := fs.Bool("no-save", false, "don't save to Sent")
	folder := fs.String("folder", "INBOX", "folder containing the message")
	args = helpers.ReorderArgs(args, map[string]bool{"no-save": true})
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("usage: %w", err)
	}

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: forward <uid>")
	}
	if len(toFlag) == 0 {
		return fmt.Errorf("usage: --to is required")
	}

	uids, err := helpers.ParseUIDs(fs.Args()[:1])
	if err != nil {
		return err
	}
	uid := uids[0]

	to, err := parseAddressFlags("to", toFlag)
	if err != nil {
		return err
	}
	if _, err := parseFromFlag(mail.Address{}, *fromAddr); err != nil {
		return err
	}

	body, htmlBody, err := bodies.Read()
	if err != nil {
		return err
	}

	acct, err := helpers.ResolveAccount(g.Config, g.Account)
	if err != nil {
		return err
	}

	client, _, err := helpers.ConnectIMAP(g.Ctx, g.Config, g.Account, g.Logger)
	if err != nil {
		return err
	}
	defer client.Close()

	original, err := client.FetchMessage(g.Ctx, *folder, uid, true)
	if err != nil {
		return err
	}

	// A forward always carries the original, in both alternatives. There is
	// no --no-quote here for that reason.
	opts := mail.BuildForwardHTML(*acct, original, to, body, htmlBody)
	if opts.From, err = parseFromFlag(opts.From, *fromAddr); err != nil {
		return err
	}
	extra, err := loadAttachments(attachFlag)
	if err != nil {
		return err
	}
	opts.Attachments = append(opts.Attachments, extra...)

	saveToSent := g.Config.Defaults.SaveToSent && !*noSave
	res, err := mail.Send(g.Ctx, *acct, client, opts, saveToSent, g.Logger)
	if err != nil {
		return err
	}

	return reportSend(g, res, "Message forwarded.")
}
