package commands

import (
	"flag"
	"fmt"

	"github.com/lgforsberg/bifrost/internal/cmdutil"
	"github.com/lgforsberg/bifrost/internal/helpers"
	"github.com/lgforsberg/bifrost/internal/output"
	"github.com/lgforsberg/bifrost/mail"
)

func Reply(g *cmdutil.GlobalFlags, args []string) error {
	fs := flag.NewFlagSet("reply", flag.ContinueOnError)
	fromAddr := fs.String("from", "", "override From address (e.g. user+tag@domain)")
	bodies := helpers.RegisterBodyFlags(fs, "reply body")
	all := fs.Bool("all", false, "reply to all recipients")
	noQuote := fs.Bool("no-quote", false, "don't quote original message")
	draft := fs.Bool("draft", false, "save a reply draft instead of sending")
	noSave := fs.Bool("no-save", false, "don't save to Sent")
	folder := fs.String("folder", "INBOX", "folder containing the message")
	args = helpers.ReorderArgs(args, map[string]bool{"all": true, "no-quote": true, "no-save": true, "draft": true})
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("usage: %w", err)
	}

	if *draft && *noSave {
		return fmt.Errorf("usage: --draft and --no-save cannot be combined")
	}

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: reply <uid>")
	}

	uids, err := helpers.ParseUIDs(fs.Args()[:1])
	if err != nil {
		return err
	}
	uid := uids[0]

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

	quoteOriginal := g.Config.Defaults.QuoteReplies && !*noQuote
	opts := mail.BuildReplyHTML(*acct, original, body, htmlBody, *all, quoteOriginal)
	if opts.From, err = parseFromFlag(opts.From, *fromAddr); err != nil {
		return err
	}
	if *draft {
		uid, err := mail.SaveDraft(g.Ctx, client, opts)
		if err != nil {
			return err
		}
		if g.JSON {
			return output.PrintJSON(g.Out(), map[string]any{"status": "saved", "uid": uid})
		}
		fmt.Fprintln(g.Out(), "Reply draft saved.")
		return nil
	}
	saveToSent := g.Config.Defaults.SaveToSent && !*noSave
	res, err := mail.Send(g.Ctx, *acct, client, opts, saveToSent, g.Logger)
	if err != nil {
		return err
	}

	return reportSend(g, res, "Reply sent.")
}
