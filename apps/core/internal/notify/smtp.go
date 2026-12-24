package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// SMTP is the adapter for the mail catcher: no TLS and no login.
type SMTP struct{ cfg config.Mail }

// NewSMTP returns the adapter.
func NewSMTP(cfg config.Mail) *SMTP { return &SMTP{cfg: cfg} }

var errLineBreak = errors.New("smtp: a line break in the address or in the subject")

// Send implements Mailer. It refuses line breaks in the address and in the subject. Its errors are
// logged, so they never quote the message, the address or what the server said about it.
func (s *SMTP) Send(ctx context.Context, m Message) error {
	if strings.ContainsAny(m.To+m.Subject, "\r\n") {
		return errLineBreak
	}
	from, err := mail.ParseAddress(s.cfg.From)
	if err != nil {
		return errors.New("smtp: MAIL_FROM is no address")
	}
	step := "connect"
	fail := func(err error) error {
		var answer *textproto.Error
		if errors.As(err, &answer) {
			return fmt.Errorf("smtp: %s: the server answered %d", step, answer.Code)
		}
		return fmt.Errorf("smtp: %s: %w", step, err)
	}

	conn, err := new(net.Dialer).DialContext(ctx, "tcp", s.cfg.SMTPAddr)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = conn.Close() }()
	// net/smtp knows no context. A connection that is closed ends whatever waits for it.
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()

	step = "greeting"
	client, err := smtp.NewClient(conn, "")
	if err != nil {
		return fail(err)
	}
	step = "sender"
	if err := client.Mail(from.Address); err != nil {
		return fail(err)
	}
	step = "recipient"
	if err := client.Rcpt(m.To); err != nil {
		if answer := (*textproto.Error)(nil); errors.As(err, &answer) && answer.Code >= 500 {
			return fmt.Errorf("%w (%w)", fail(err), ErrRefused)
		}
		return fail(err)
	}
	step = "content"
	body, err := client.Data()
	if err != nil {
		return fail(err)
	}
	if _, err := body.Write(encode(from, m, time.Now())); err != nil {
		return fail(err)
	}
	if err := body.Close(); err != nil { // only now has the server taken the message
		return fail(err)
	}
	_ = client.Quit() // an error here would send the message twice
	return nil
}

// encode returns the message in the form of RFC 5322, in ASCII.
func encode(from *mail.Address, m Message, now time.Time) []byte {
	_, domain, _ := strings.Cut(from.Address, "@")
	var b bytes.Buffer
	for _, header := range [][2]string{
		{"From", from.String()},
		{"To", (&mail.Address{Address: m.To}).String()},
		{"Subject", mime.QEncoding.Encode("utf-8", m.Subject)},
		{"Date", now.UTC().Format(time.RFC1123Z)},
		{"Message-ID", "<" + ids.New().String() + "@" + domain + ">"},
		{"Auto-Submitted", "auto-generated"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
	} {
		b.WriteString(header[0] + ": " + header[1] + "\r\n")
	}
	b.WriteString("\r\n")
	w := quotedprintable.NewWriter(&b)
	_, _ = w.Write([]byte(m.Text)) // a buffer takes everything
	_ = w.Close()
	return b.Bytes()
}
