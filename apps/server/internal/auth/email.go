package auth

import (
	"bytes"
	"fmt"
	"net/smtp"
	"strings"
	"text/template"
)

// sendEmail delivers mail through a local SMTP relay (Mailpit in dev). The
// relay address comes from config and may be disabled entirely.
func (s *AuthService) sendEmail(to, subject, body string) error {
	if !s.cfg.SMTP.Enable || s.cfg.SMTP.Host == "" {
		return nil
	}
	msg := bytes.NewBuffer(nil)
	fmt.Fprintf(msg, "From: %s\r\n", s.cfg.SMTP.From)
	fmt.Fprintf(msg, "To: %s\r\n", to)
	fmt.Fprintf(msg, "Subject: %s\r\n", subject)
	fmt.Fprintf(msg, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(msg, "Content-Type: text/plain; charset=utf-8\r\n")
	fmt.Fprintf(msg, "\r\n%s\r\n", body)

	addr := fmt.Sprintf("%s:%d", s.cfg.SMTP.Host, s.cfg.SMTP.Port)
	// The envelope MAIL FROM must be a bare address; the display-name form is
	// only valid in the From: header. Mid-tier relays reject it otherwise.
	return smtp.SendMail(addr, nil, envelopeFrom(s.cfg.SMTP.From), []string{to}, msg.Bytes())
}

// envelopeFrom extracts the address inside <...> from a From header value, or
// returns it unchanged when no display name is present.
func envelopeFrom(hdr string) string {
	if i := strings.IndexByte(hdr, '<'); i >= 0 {
		addr := strings.TrimSuffix(hdr[i+1:], ">")
		return strings.TrimSpace(addr)
	}
	return strings.TrimSpace(hdr)
}

const otpEmailTemplate = `Hello,

Your Morse verification code is: {{.Code}}

It expires in 10 minutes. If you did not request this code, ignore this email.
`

func (s *AuthService) sendOTPEmail(to, code string) error {
	var body bytes.Buffer
	t := template.Must(template.New("otp").Parse(otpEmailTemplate))
	if err := t.Execute(&body, map[string]string{"Code": code}); err != nil {
		return err
	}
	return s.sendEmail(to, "Your Morse verification code", body.String())
}
