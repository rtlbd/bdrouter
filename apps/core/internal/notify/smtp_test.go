package notify

import (
	"bufio"
	"context"
	"errors"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

// serve answers one connection as a mail server does, and refuses the recipients that contain "refused".
func serve(t *testing.T) (address string, received <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	messages := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		say := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
		lines := bufio.NewReader(conn)
		say("220 test")
		var envelope strings.Builder
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			switch command := strings.ToUpper(strings.Fields(line)[0]); command {
			case "EHLO", "MAIL", "RCPT":
				if strings.Contains(line, "refused") {
					say("550 no such user " + line[8:])
					continue
				}
				if command != "EHLO" {
					envelope.WriteString(line)
				}
				say("250 ok")
			case "DATA":
				say("354 go on")
				for line != ".\r\n" {
					if line, err = lines.ReadString('\n'); err != nil {
						return
					}
					envelope.WriteString(line)
				}
				say("250 ok")
				messages <- envelope.String()
			default: // QUIT
				say("221 bye")
				return
			}
		}
	}()
	return listener.Addr().String(), messages
}

func TestSMTPSendsWhatWasWritten(t *testing.T) {
	address, received := serve(t)
	s := NewSMTP(config.Mail{SMTPAddr: address, From: "no-reply@example.invalid"})
	text := "Hello,\n\n.\nhttps://console.example/verify-email#token=" + strings.Repeat("x", 100) + "\n– ঢাকা\n"
	if err := s.Send(t.Context(), Message{To: "a@example.invalid", Subject: "Confirm – ঢাকা", Text: text}); err != nil {
		t.Fatal(err)
	}
	envelope, message, _ := strings.Cut(<-received, "DATA")
	if message == "" { // the command itself is not part of what was collected
		lines := strings.SplitN(envelope, "\r\n", 3)
		envelope, message = lines[0]+"\n"+lines[1], lines[2]
	}
	if !strings.Contains(envelope, "FROM:<no-reply@example.invalid>") || !strings.Contains(envelope, "TO:<a@example.invalid>") {
		t.Errorf("envelope %q", envelope)
	}
	m, err := mail.ReadMessage(strings.NewReader(message))
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
	body, err := io.ReadAll(quotedprintable.NewReader(m.Body))
	got := strings.ReplaceAll(strings.TrimSuffix(string(body), ".\r\n"), "\r\n", "\n")
	if want := strings.Replace(text, "\n.\n", "\n..\n", 1); err != nil || got != want || subject != "Confirm – ঢাকা" {
		t.Errorf("subject %q, body %q, %v", subject, got, err)
	}
	for _, line := range strings.Split(message, "\r\n") {
		if len(line) > 78 {
			t.Errorf("a line of %d bytes", len(line))
		}
	}
	if _, err := m.Header.Date(); err != nil || m.Header.Get("Message-ID") == "" || m.Header.Get("To") != "<a@example.invalid>" {
		t.Errorf("header %v, %v", m.Header, err)
	}
}

func TestSMTPRefusesLineBreaks(t *testing.T) {
	s := NewSMTP(config.Mail{SMTPAddr: "127.0.0.1:1", From: "no-reply@example.invalid"})
	for _, m := range []Message{
		{To: "a@example.invalid\r\nBcc: b@example.invalid", Subject: "a"},
		{To: "a@example.invalid", Subject: "a\nBcc: b@example.invalid"},
	} {
		if err := s.Send(t.Context(), m); !errors.Is(err, errLineBreak) {
			t.Errorf("%+v: %v", m, err)
		}
	}
}

func TestSMTPErrorsDoNotQuoteTheAddress(t *testing.T) {
	address, _ := serve(t)
	s := NewSMTP(config.Mail{SMTPAddr: address, From: "no-reply@example.invalid"})
	err := s.Send(t.Context(), Message{To: "refused@example.invalid", Subject: "a"})
	if err == nil || err.Error() != "smtp: recipient: the server answered 550 (the recipient was refused)" {
		t.Errorf("got %v", err)
	}
}

// Anybody can ask for an email to an address that the server refuses. Such a message must not occupy a
// worker for the pauses between the tries.
func TestARefusedRecipientIsNotTriedAgain(t *testing.T) {
	address, _ := serve(t)
	q := newQueue(nil)
	q.mailer = NewSMTP(config.Mail{SMTPAddr: address, From: "no-reply@example.invalid"})
	began := time.Now()
	q.do(t.Context(), Ready(Message{To: "refused@example.invalid", Subject: "a"}))
	if took := time.Since(began); took >= firstPause || q.count("send_failed") != 1 {
		t.Errorf("%s, %d alerts", took, q.count("send_failed"))
	}
}

// A server that accepts the connection and then says nothing must not block a worker.
func TestSMTPEndsWithItsContext(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	began := time.Now()
	err = NewSMTP(config.Mail{SMTPAddr: listener.Addr().String(), From: "no-reply@example.invalid"}).Send(ctx, Message{To: "a@example.invalid"})
	if err == nil || time.Since(began) > 5*time.Second {
		t.Errorf("got %v after %s", err, time.Since(began))
	}
}
