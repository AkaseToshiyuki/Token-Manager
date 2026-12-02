package alerts

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

type smtpTestReader struct{ next byte }

func (reader *smtpTestReader) Read(buffer []byte) (int, error) {
	reader.next++
	for index := range buffer {
		buffer[index] = reader.next
	}
	return len(buffer), nil
}

type recordingSender struct {
	messages []SMTPMessage
	err      error
}

func (sender *recordingSender) Send(_ context.Context, message SMTPMessage) error {
	message.Password = append([]byte(nil), message.Password...)
	message.Recipients = append([]string(nil), message.Recipients...)
	sender.messages = append(sender.messages, message)
	return sender.err
}

func TestSMTPSettingsVersionOutboxDispatchAndRetry(t *testing.T) {
	database, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "smtp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, statement := range []string{
		`INSERT INTO admin_users(id, username, display_name, role, password_hash, active, password_changed_at, created_at, updated_at)
         VALUES ('owner-1', 'owner', 'Owner', 'owner', 'hash', 1, 1, 1, 1)`,
		`INSERT INTO backends(id, name, base_url, configured_provider, enabled, revision, created_at, updated_at)
         VALUES ('backend-1', 'Local Llama', 'http://127.0.0.1:8000', 'auto', 0, 1, 1, 1)`,
	} {
		if _, err := database.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	now := time.UnixMilli(1_000).UTC()
	repository, err := NewRepository(database.DB(),
		WithClock(func() time.Time { return now }),
		WithRandom(&smtpTestReader{}),
		WithMasterKey([]byte("0123456789abcdef0123456789abcdef")),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithAuditMetadata(context.Background(), AuditMetadata{ActorAdminID: "owner-1", RequestID: "request-1", RemoteAddr: "local"})
	password := []byte("smtp-password")
	settings, err := repository.UpdateSMTPSettings(ctx, UpdateSMTPInput{
		ExpectedRevision: 0, Enabled: true, Host: "smtp.example.test", Port: 587,
		TLSMode: TLSStartTLS, Username: "mailer@example.test",
		PasswordAction: PasswordSet, Password: password,
		FromAddress: "mailer@example.test", Recipients: []string{"first@example.test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if settings.Revision != 1 || !settings.PasswordConfigured || bytes.Contains(password, []byte("smtp")) {
		t.Fatalf("settings=%+v password was not cleared=%q", settings, password)
	}
	var stored []byte
	if err := database.DB().QueryRow(`SELECT password_ciphertext FROM notification_channel_versions WHERE version = 1`).Scan(&stored); err != nil || bytes.Contains(stored, []byte("smtp-password")) {
		t.Fatalf("stored SMTP secret err=%v value=%q", err, stored)
	}
	firstDelivery, err := repository.EnqueueTestNotification(ctx)
	if err != nil || firstDelivery.Status != DeliveryPending {
		t.Fatalf("first delivery=%+v err=%v", firstDelivery, err)
	}
	now = now.Add(time.Second)
	for name, change := range map[string]func(*UpdateSMTPInput){
		"host":    func(i *UpdateSMTPInput) { i.Host = "other.example.test" },
		"port":    func(i *UpdateSMTPInput) { i.Port++ },
		"TLS":     func(i *UpdateSMTPInput) { i.TLSMode = TLSImplicit },
		"account": func(i *UpdateSMTPInput) { i.Username = "other" },
	} {
		t.Run("retain rejects changed "+name, func(t *testing.T) {
			i := UpdateSMTPInput{ExpectedRevision: 1, Enabled: false, Host: settings.Host, Port: settings.Port,
				TLSMode: settings.TLSMode, Username: settings.Username, PasswordAction: PasswordRetain,
				FromAddress: settings.FromAddress, Recipients: settings.Recipients}
			change(&i)
			if _, err := repository.UpdateSMTPSettings(ctx, i); !errors.Is(err, ErrPasswordDestinationChanged) {
				t.Fatalf("retain: %v", err)
			}
		})
	}
	settings, err = repository.UpdateSMTPSettings(ctx, UpdateSMTPInput{
		ExpectedRevision: 1, Enabled: true, Host: "SMTP.example.test", Port: 587,
		TLSMode: TLSStartTLS, Username: "mailer@example.test", PasswordAction: PasswordRetain,
		FromAddress: "mailer@example.test", Recipients: []string{"second@example.test"},
	})
	if err != nil || settings.Revision != 2 {
		t.Fatalf("versioned settings=%+v err=%v", settings, err)
	}
	sender := &recordingSender{}
	processed, err := repository.DispatchOne(context.Background(), sender)
	if err != nil || !processed || len(sender.messages) != 1 || sender.messages[0].Recipients[0] != "first@example.test" || string(sender.messages[0].Password) != "smtp-password" {
		t.Fatalf("snapshot dispatch processed=%v err=%v messages=%+v", processed, err, sender.messages)
	}
	delivery, err := repository.getDelivery(context.Background(), firstDelivery.ID)
	if err != nil || delivery.Status != DeliverySent || delivery.AttemptCount != 1 {
		t.Fatalf("sent delivery=%+v err=%v", delivery, err)
	}

	secondDelivery, err := repository.EnqueueTestNotification(ctx)
	if err != nil {
		t.Fatal(err)
	}
	failing := &recordingSender{err: &DeliveryError{Code: "smtp_temporary_failure", err: errors.New("temporary")}}
	if code := deliveryErrorCode(failing.err); code != "smtp_temporary_failure" {
		t.Fatalf("delivery error classification=%q", code)
	}
	if processed, err := repository.DispatchOne(context.Background(), failing); err != nil || !processed {
		t.Fatalf("failed dispatch processed=%v err=%v", processed, err)
	}
	delivery, err = repository.getDelivery(context.Background(), secondDelivery.ID)
	if err != nil || delivery.Status != DeliveryPending || delivery.AttemptCount != 1 ||
		delivery.LastErrorCode == nil || *delivery.LastErrorCode != "smtp_temporary_failure" ||
		delivery.NextAttemptAt != now.Add(time.Minute).UnixMilli() {
		code := "<nil>"
		if delivery.LastErrorCode != nil {
			code = *delivery.LastErrorCode
		}
		t.Fatalf("retry delivery=%+v code=%q expected_next=%d err=%v", delivery, code, now.Add(time.Minute).UnixMilli(), err)
	}
	if processed, err := repository.DispatchOne(context.Background(), sender); err != nil || processed {
		t.Fatalf("early retry processed=%v err=%v", processed, err)
	}
	now = now.Add(time.Minute)
	if processed, err := repository.DispatchOne(context.Background(), sender); err != nil || !processed {
		t.Fatalf("retry dispatch processed=%v err=%v", processed, err)
	}
	delivery, err = repository.getDelivery(context.Background(), secondDelivery.ID)
	if err != nil || delivery.Status != DeliverySent || delivery.AttemptCount != 2 {
		t.Fatalf("retried delivery=%+v err=%v", delivery, err)
	}

	terminalDelivery, err := repository.EnqueueTestNotification(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := int64(1); attempt <= maximumAttempts; attempt++ {
		if processed, dispatchErr := repository.DispatchOne(context.Background(), failing); dispatchErr != nil || !processed {
			t.Fatalf("terminal attempt %d processed=%v err=%v", attempt, processed, dispatchErr)
		}
		delivery, err = repository.getDelivery(context.Background(), terminalDelivery.ID)
		if err != nil {
			t.Fatal(err)
		}
		if attempt < maximumAttempts {
			if delivery.Status != DeliveryPending || delivery.AttemptCount != attempt {
				t.Fatalf("terminal retry %d delivery=%+v", attempt, delivery)
			}
			now = time.UnixMilli(delivery.NextAttemptAt)
		}
	}
	delivery, err = repository.getDelivery(context.Background(), terminalDelivery.ID)
	if err != nil || delivery.Status != DeliveryFailed || delivery.AttemptCount != maximumAttempts {
		t.Fatalf("terminal failed delivery=%+v err=%v", delivery, err)
	}

	insertHealthEvent(t, database, "unknown", "unhealthy", "closed", "open", "circuit_opened", now.UnixMilli())
	if _, err := repository.ReconcileHealthEvents(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	insertHealthEvent(t, database, "unhealthy", "healthy", "open", "closed", "circuit_recovered", now.Add(time.Second).UnixMilli())
	if _, err := repository.ReconcileHealthEvents(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	var opened, resolved int
	if err := database.DB().QueryRow(`SELECT COUNT(*) FROM notification_outbox WHERE event_type = 'incident_opened'`).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if err := database.DB().QueryRow(`SELECT COUNT(*) FROM notification_outbox WHERE event_type = 'incident_resolved'`).Scan(&resolved); err != nil || opened != 1 || resolved != 1 {
		t.Fatalf("incident notifications opened=%d resolved=%d err=%v", opened, resolved, err)
	}
	if _, err := database.DB().Exec(`UPDATE notification_channel_versions SET host = 'tampered' WHERE version = 1`); err == nil {
		t.Fatal("SMTP version was updated")
	}
	next := UpdateSMTPInput{ExpectedRevision: settings.Revision, Host: "new.example.test", Port: 465,
		TLSMode: TLSImplicit, Username: "new-account", PasswordAction: PasswordSet, Password: []byte("new-fixture"),
		FromAddress: settings.FromAddress, Recipients: settings.Recipients}
	replaced, err := repository.UpdateSMTPSettings(ctx, next)
	if err != nil || !replaced.PasswordConfigured || replaced.Host != next.Host {
		t.Fatalf("explicit replacement: %v", err)
	}
	next.ExpectedRevision, next.Host, next.Username, next.PasswordAction, next.Password = replaced.Revision, "clear.example.test", "", PasswordClear, nil
	cleared, err := repository.UpdateSMTPSettings(ctx, next)
	if err != nil || cleared.PasswordConfigured {
		t.Fatalf("explicit clear: %v", err)
	}
	next.ExpectedRevision, next.Host, next.PasswordAction = cleared.Revision, "no-secret.example.test", PasswordRetain
	if _, err := repository.UpdateSMTPSettings(ctx, next); err != nil {
		t.Fatalf("retain with no saved password: %v", err)
	}
}

func TestSMTPValidationRejectsUnsafeConfiguration(t *testing.T) {
	valid := UpdateSMTPInput{
		ExpectedRevision: 0, Enabled: true, Host: "smtp.example.test", Port: 465,
		TLSMode: TLSImplicit, PasswordAction: PasswordClear,
		FromAddress: "sender@example.test", Recipients: []string{"owner@example.test"},
	}
	for _, mutate := range []func(*UpdateSMTPInput){
		func(input *UpdateSMTPInput) { input.Host = "smtp.example.test:25" },
		func(input *UpdateSMTPInput) { input.TLSMode = "plain" },
		func(input *UpdateSMTPInput) { input.FromAddress = "Display <sender@example.test>" },
		func(input *UpdateSMTPInput) { input.Recipients = []string{"owner@example.test", "OWNER@example.test"} },
	} {
		candidate := valid
		mutate(&candidate)
		if validSMTPInput(candidate) {
			t.Fatalf("unsafe SMTP input accepted: %+v", candidate)
		}
	}
}
