package commands

import (
	"errors"
	"flag"
	"fmt"
	netmail "net/mail"
	"os"
	"path/filepath"
	"strings"

	"github.com/lgforsberg/bifrost/internal/cmdutil"
	"github.com/lgforsberg/bifrost/internal/helpers"
	"github.com/lgforsberg/bifrost/internal/output"
	"github.com/lgforsberg/bifrost/mail"
)

func Send(g *cmdutil.GlobalFlags, args []string) error {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	var toFlag, ccFlag, bccFlag, attachFlag helpers.StringSliceFlag
	fs.Var(&toFlag, "to", "recipient (repeatable)")
	fs.Var(&ccFlag, "cc", "CC recipient (repeatable)")
	fs.Var(&bccFlag, "bcc", "BCC recipient (repeatable)")
	fs.Var(&attachFlag, "attach", "attachment file path (repeatable)")
	fromAddr := fs.String("from", "", "override From address (e.g. user+tag@domain)")
	subject := fs.String("subject", "", "message subject")
	bodies := helpers.RegisterBodyFlags(fs, "message body")
	noSave := fs.Bool("no-save", false, "don't save to Sent")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("usage: %w", err)
	}

	if len(toFlag) == 0 {
		return fmt.Errorf("usage: --to is required")
	}
	if *subject == "" {
		return fmt.Errorf("usage: --subject is required")
	}

	to, err := parseAddressFlags("to", toFlag)
	if err != nil {
		return err
	}
	cc, err := parseAddressFlags("cc", ccFlag)
	if err != nil {
		return err
	}
	bcc, err := parseAddressFlags("bcc", bccFlag)
	if err != nil {
		return err
	}
	// Checked for its form here, ahead of the account lookup that supplies
	// what it overrides.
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

	attachments, err := loadAttachments(attachFlag)
	if err != nil {
		return err
	}

	from, err := parseFromFlag(mail.Address{Name: acct.DisplayName, Address: acct.Address}, *fromAddr)
	if err != nil {
		return err
	}

	opts := mail.SendOptions{
		From:        from,
		To:          to,
		Cc:          cc,
		Bcc:         bcc,
		Subject:     *subject,
		TextBody:    body,
		HTMLBody:    htmlBody,
		Attachments: attachments,
	}

	client, _, err := helpers.ConnectIMAP(g.Ctx, g.Config, g.Account, g.Logger)
	if err != nil {
		return err
	}
	defer client.Close()

	saveToSent := g.Config.Defaults.SaveToSent && !*noSave
	res, err := mail.Send(g.Ctx, *acct, client, opts, saveToSent, g.Logger)
	if err != nil {
		return err
	}

	return reportSend(g, res, "Message sent.")
}

// sendResponse is the JSON shape shared by the commands that deliver a
// message. Warnings describe follow-up steps that failed after delivery
// succeeded, so they never change the status or the exit code.
type sendResponse struct {
	Status    string   `json:"status"`
	MessageID string   `json:"messageId,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

// reportSend writes the outcome in whichever output mode is active. In table
// mode warnings go to stderr, keeping stdout usable in a pipeline.
func reportSend(g *cmdutil.GlobalFlags, res mail.SendResult, humanMsg string) error {
	if g.JSON {
		return output.PrintJSON(g.Out(), sendResponse{
			Status:    "sent",
			MessageID: res.MessageID,
			Warnings:  res.Warnings,
		})
	}

	for _, w := range res.Warnings {
		fmt.Fprintf(g.Err(), "warning: %s\n", output.Line(w))
	}
	fmt.Fprintln(g.Out(), humanMsg)
	return nil
}

// parseAddressFlags reads the values of a recipient flag such as --to. Each
// value is an address, a "Name <address>", or several of either separated by
// commas, and the flag may be repeated. Anything else is a usage error that
// names the flag and the value, raised before the command does anything: a
// value taken as written becomes a recipient no server accepts, or, in a
// draft, a header that reads back as nobody.
func parseAddressFlags(flag string, values []string) ([]mail.Address, error) {
	var addrs []mail.Address
	for _, value := range values {
		parsed, err := parseAddresses(value)
		if err != nil {
			return nil, fmt.Errorf("usage: --%s %q is not an email address: %v", flag, value, err)
		}
		addrs = append(addrs, parsed...)
	}
	return addrs, nil
}

// parseFromFlag reads --from, which replaces the account's address as the
// sender. It is one address. A display name given with it replaces the
// account's; without one the account's name stays.
func parseFromFlag(from mail.Address, value string) (mail.Address, error) {
	if value == "" {
		return from, nil
	}
	parsed, err := parseAddresses(value)
	if err == nil && len(parsed) != 1 {
		err = fmt.Errorf("%d addresses where one is expected", len(parsed))
	}
	if err != nil {
		return from, fmt.Errorf("usage: --from %q is not an email address: %v", value, err)
	}
	from.Address = parsed[0].Address
	if parsed[0].Name != "" {
		from.Name = parsed[0].Name
	}
	return from, nil
}

func parseAddresses(value string) ([]mail.Address, error) {
	// The parser reads header syntax, in which a line break followed by
	// space continues the value. Nothing typed as one address has one.
	if strings.ContainsAny(value, "\r\n") {
		return nil, errors.New("it contains a line break")
	}
	list, err := netmail.ParseAddressList(value)
	if err != nil {
		return nil, errors.New(strings.TrimPrefix(err.Error(), "mail: "))
	}
	addrs := make([]mail.Address, len(list))
	for i, a := range list {
		addrs[i] = mail.Address{Name: a.Name, Address: a.Address}
	}
	return addrs, nil
}

func loadAttachments(paths []string) ([]mail.Attachment, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	attachments := make([]mail.Attachment, 0, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading attachment %s: %w", path, err)
		}
		filename := filepath.Base(path)
		attachments = append(attachments, mail.Attachment{
			Filename: filename,
			Data:     data,
			Size:     int64(len(data)),
		})
	}
	return attachments, nil
}
