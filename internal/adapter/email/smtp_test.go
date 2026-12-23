package email

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/recurso-dev/recurso/internal/core/port"
)

func TestSMTPSender_SendPlainAndTLSFailFast(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	portNum, _ := strconv.Atoi(portStr)

	gotData := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		r := bufio.NewReader(conn)
		_, _ = fmt.Fprint(conn, "220 mock-smtp ESMTP\r\n")
		inData := false
		var body strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					gotData <- body.String()
					_, _ = fmt.Fprint(conn, "250 OK\r\n")
					inData = false
					continue
				}
				body.WriteString(line)
				continue
			}
			upper := strings.ToUpper(line)
			switch {
			case strings.HasPrefix(upper, "EHLO"):
				_, _ = fmt.Fprint(conn, "250-mock-smtp\r\n250 AUTH PLAIN\r\n")
			case strings.HasPrefix(upper, "AUTH"):
				_, _ = fmt.Fprint(conn, "235 OK\r\n")
			case strings.HasPrefix(upper, "MAIL"), strings.HasPrefix(upper, "RCPT"):
				_, _ = fmt.Fprint(conn, "250 OK\r\n")
			case strings.HasPrefix(upper, "DATA"):
				inData = true
				_, _ = fmt.Fprint(conn, "354 End data with <CR><LF>.<CR><LF>\r\n")
			case strings.HasPrefix(upper, "QUIT"):
				_, _ = fmt.Fprint(conn, "221 Bye\r\n")
				return
			default:
				_, _ = fmt.Fprint(conn, "250 OK\r\n")
			}
		}
	}()

	// Note: net/smtp refuses PLAIN auth over unencrypted connections to non-localhost
	// hosts unless Host is literally "localhost" or 127.0.0.1 is allowed? In Go stdlib,
	// PlainAuth explicitly allows "localhost", "127.0.0.1", "::1".
	sender := NewSMTPSender(SMTPConfig{
		Host:     "127.0.0.1",
		Port:     portNum,
		Username: "u",
		Password: "p",
		From:     "noreply@example.com",
		FromName: "Recurso",
		UseTLS:   false,
	})
	err = sender.Send(context.Background(), port.EmailMessage{
		To:       "buyer@example.com",
		Subject:  "Invoice Ready",
		ReplyTo:  "support@example.com",
		HTMLBody: "<p>Hello</p>",
	})
	if err != nil {
		t.Fatalf("Send plain failed: %v", err)
	}

	raw := <-gotData
	for _, want := range []string{
		"From: Recurso <noreply@example.com>",
		"To: buyer@example.com",
		"Subject: Invoice Ready",
		"Reply-To: support@example.com",
		"<p>Hello</p>",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("SMTP message missing %q\ngot:\n%s", want, raw)
		}
	}

	// Verify canceled context fails fast on TLS dial.
	tlsSender := NewSMTPSender(SMTPConfig{
		Host:   "127.0.0.1",
		Port:   portNum,
		From:   "noreply@example.com",
		UseTLS: true,
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tlsSender.Send(ctx, port.EmailMessage{To: "a@b.com", Subject: "s"}); err == nil {
		t.Fatal("expected TLS dial error on canceled context")
	}
}
