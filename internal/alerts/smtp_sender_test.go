package alerts

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

func TestSMTPSenderDeliversOverVerifiedImplicitTLS(t *testing.T) {
	certificate, roots := smtpTestCertificate(t)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan string, 1)
	serverErrors := make(chan error, 1)
	go serveSMTPFixture(listener, received, serverErrors)
	port := listener.Addr().(*net.TCPAddr).Port
	sender := SMTPSender{tlsConfig: &tls.Config{RootCAs: roots}, timeout: 5 * time.Second}
	err = sender.Send(context.Background(), SMTPMessage{
		Host: "127.0.0.1", Port: port, TLSMode: TLSImplicit,
		FromAddress: "sender@example.test", Recipients: []string{"owner@example.test"},
		MessageID: "<notification-test@tokenmanager.invalid>",
		Subject:   "TokenManager 恢复通知", Body: "Backend recovered.\r\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-serverErrors:
		t.Fatal(err)
	case message := <-received:
		if !strings.Contains(message, "Message-ID: <notification-test@tokenmanager.invalid>") ||
			!strings.Contains(message, "Content-Transfer-Encoding: quoted-printable") ||
			strings.Contains(message, "smtp-password") {
			t.Fatalf("unexpected SMTP message: %s", message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SMTP fixture did not receive a message")
	}
}

func TestSMTPSenderRefusesSTARTTLSDowngrade(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan error, 1)
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer connection.Close()
		reader := bufio.NewReader(connection)
		writer := bufio.NewWriter(connection)
		_, _ = writer.WriteString("220 smtp.test ESMTP\r\n")
		_ = writer.Flush()
		line, err := reader.ReadString('\n')
		if err == nil && strings.HasPrefix(strings.ToUpper(line), "EHLO ") {
			_, _ = writer.WriteString("250 smtp.test\r\n")
			_ = writer.Flush()
		}
		done <- err
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	err = (SMTPSender{timeout: 5 * time.Second}).Send(context.Background(), SMTPMessage{
		Host: "127.0.0.1", Port: port, TLSMode: TLSStartTLS,
		FromAddress: "sender@example.test", Recipients: []string{"owner@example.test"},
		MessageID: "<notification-test@tokenmanager.invalid>", Subject: "test", Body: "test",
	})
	if deliveryErrorCode(err) != "smtp_starttls_unavailable" {
		t.Fatalf("STARTTLS downgrade error=%v code=%s", err, deliveryErrorCode(err))
	}
	if serverErr := <-done; serverErr != nil {
		t.Fatal(serverErr)
	}
}

func serveSMTPFixture(listener net.Listener, received chan<- string, failures chan<- error) {
	connection, err := listener.Accept()
	if err != nil {
		failures <- err
		return
	}
	defer connection.Close()
	reader := bufio.NewReader(connection)
	writer := bufio.NewWriter(connection)
	write := func(value string) bool {
		if _, err := writer.WriteString(value); err != nil {
			failures <- err
			return false
		}
		if err := writer.Flush(); err != nil {
			failures <- err
			return false
		}
		return true
	}
	if !write("220 smtp.test ESMTP\r\n") {
		return
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			failures <- err
			return
		}
		command := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(command, "EHLO "):
			if !write("250-smtp.test\r\n250 8BITMIME\r\n") {
				return
			}
		case strings.HasPrefix(command, "MAIL FROM:") || strings.HasPrefix(command, "RCPT TO:"):
			if !write("250 OK\r\n") {
				return
			}
		case command == "DATA":
			if !write("354 End data with <CR><LF>.<CR><LF>\r\n") {
				return
			}
			var message strings.Builder
			for {
				dataLine, err := reader.ReadString('\n')
				if err != nil {
					failures <- err
					return
				}
				if dataLine == ".\r\n" {
					break
				}
				message.WriteString(dataLine)
			}
			received <- message.String()
			if !write("250 queued\r\n") {
				return
			}
		case command == "QUIT":
			_ = write("221 bye\r\n")
			return
		default:
			if !write("500 unsupported\r\n") {
				return
			}
		}
	}
}

func smtpTestCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "smtp.test"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}),
	)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	return certificate, roots
}
