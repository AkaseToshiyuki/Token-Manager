package alerts

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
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
)

const smtpOperationTimeout = 30 * time.Second

type SMTPMessage struct {
	Host        string
	Port        int
	TLSMode     TLSMode
	Username    string
	Password    []byte
	FromAddress string
	Recipients  []string
	MessageID   string
	Subject     string
	Body        string
}

type MessageSender interface {
	Send(context.Context, SMTPMessage) error
}

type SMTPSender struct {
	tlsConfig *tls.Config
	timeout   time.Duration
}

type DeliveryError struct {
	Code string
	err  error
}

func (failure *DeliveryError) Error() string { return failure.Code }
func (failure *DeliveryError) Unwrap() error { return failure.err }

func (sender SMTPSender) Send(ctx context.Context, message SMTPMessage) error {
	address := net.JoinHostPort(message.Host, fmt.Sprintf("%d", message.Port))
	timeout := sender.timeout
	if timeout <= 0 {
		timeout = smtpOperationTimeout
	}
	dialer := &net.Dialer{Timeout: min(10*time.Second, timeout)}
	var tlsConfig *tls.Config
	if sender.tlsConfig == nil {
		tlsConfig = &tls.Config{}
	} else {
		tlsConfig = sender.tlsConfig.Clone()
	}
	tlsConfig.MinVersion = max(tlsConfig.MinVersion, uint16(tls.VersionTLS12))
	tlsConfig.ServerName = message.Host
	var connection net.Conn
	var err error
	if message.TLSMode == TLSImplicit {
		connection, err = tls.DialWithDialer(dialer, "tcp", address, tlsConfig)
	} else {
		connection, err = dialer.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return deliveryFailure("smtp_connect_failed", err)
	}
	defer connection.Close()
	cancelWatchDone := make(chan struct{})
	defer close(cancelWatchDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = connection.Close()
		case <-cancelWatchDone:
		}
	}()
	deadline := time.Now().Add(timeout)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	if err := connection.SetDeadline(deadline); err != nil {
		return deliveryFailure("smtp_connect_failed", err)
	}
	client, err := smtp.NewClient(connection, message.Host)
	if err != nil {
		return deliveryFailure("smtp_protocol_failed", err)
	}
	defer client.Close()
	if message.TLSMode == TLSStartTLS {
		if supported, _ := client.Extension("STARTTLS"); !supported {
			return deliveryFailure("smtp_starttls_unavailable", errors.New("STARTTLS is unavailable"))
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return deliveryFailure("smtp_tls_failed", err)
		}
	}
	if message.Username != "" {
		if err := client.Auth(smtp.PlainAuth("", message.Username, string(message.Password), message.Host)); err != nil {
			return deliveryFailure("smtp_auth_failed", err)
		}
	}
	if err := client.Mail(message.FromAddress); err != nil {
		return deliveryFailure("smtp_sender_rejected", err)
	}
	for _, recipient := range message.Recipients {
		if err := client.Rcpt(recipient); err != nil {
			return deliveryFailure("smtp_recipient_rejected", err)
		}
	}
	data, err := client.Data()
	if err != nil {
		return deliveryFailure("smtp_data_rejected", err)
	}
	encoded, err := encodeSMTPMessage(message)
	if err != nil {
		_ = data.Close()
		return deliveryFailure("smtp_message_failed", err)
	}
	if _, err := data.Write(encoded); err != nil {
		_ = data.Close()
		return deliveryFailure("smtp_write_failed", err)
	}
	if err := data.Close(); err != nil {
		return deliveryFailure("smtp_write_failed", err)
	}
	if err := client.Quit(); err != nil {
		return deliveryFailure("smtp_protocol_failed", err)
	}
	return nil
}

func encodeSMTPMessage(message SMTPMessage) ([]byte, error) {
	var result bytes.Buffer
	writer := bufio.NewWriter(&result)
	headers := [][2]string{
		{"From", (&mail.Address{Address: message.FromAddress}).String()},
		{"To", joinMailAddresses(message.Recipients)},
		{"Message-ID", message.MessageID},
		{"Date", time.Now().UTC().Format(time.RFC1123Z)},
		{"Subject", mime.QEncoding.Encode("utf-8", message.Subject)},
		{"MIME-Version", "1.0"},
		{"Content-Type", `text/plain; charset="utf-8"`},
		{"Content-Transfer-Encoding", "quoted-printable"},
	}
	for _, header := range headers {
		if strings.ContainsAny(header[1], "\r\n") {
			return nil, errors.New("SMTP header contains newline")
		}
		if _, err := fmt.Fprintf(writer, "%s: %s\r\n", header[0], header[1]); err != nil {
			return nil, err
		}
	}
	if _, err := writer.WriteString("\r\n"); err != nil {
		return nil, err
	}
	if err := writer.Flush(); err != nil {
		return nil, err
	}
	quoted := quotedprintable.NewWriter(&result)
	if _, err := quoted.Write([]byte(message.Body)); err != nil {
		return nil, err
	}
	if err := quoted.Close(); err != nil {
		return nil, err
	}
	return result.Bytes(), nil
}

func joinMailAddresses(values []string) string {
	formatted := make([]string, len(values))
	for index, value := range values {
		formatted[index] = (&mail.Address{Address: value}).String()
	}
	return strings.Join(formatted, ", ")
}

func deliveryFailure(code string, err error) error {
	var protocolError *textproto.Error
	if errors.As(err, &protocolError) && protocolError.Code >= 400 && protocolError.Code < 500 {
		code = "smtp_temporary_failure"
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		code = "smtp_timeout"
	}
	return &DeliveryError{Code: code, err: err}
}

func deliveryErrorCode(err error) string {
	var failure *DeliveryError
	if errors.As(err, &failure) && validErrorCode(failure.Code) {
		return failure.Code
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	return "smtp_internal_error"
}

func validErrorCode(value string) bool {
	if len(value) < 1 || len(value) > 64 {
		return false
	}
	for index := range len(value) {
		character := value[index]
		if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '_' {
			continue
		}
		return false
	}
	return true
}
