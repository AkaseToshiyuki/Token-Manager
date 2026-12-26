package alerts

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

type stalledMail struct{ started, release chan struct{} }

func (s stalledMail) Send(ctx context.Context, _ SMTPMessage) error {
	select {
	case <-s.started:
	default:
		close(s.started)
	}
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestReconcileContinuesDuringSlowDelivery(t *testing.T) {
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
		WithMasterKey(make([]byte, 32)),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithAuditMetadata(context.Background(), AuditMetadata{ActorAdminID: "owner-1", RequestID: "request-1", RemoteAddr: "local"})

	_, err = repository.UpdateSMTPSettings(ctx, UpdateSMTPInput{Enabled: true, Host: "mail.example.test", Port: 587, TLSMode: TLSStartTLS, PasswordAction: PasswordClear, FromAddress: "from@example.test", Recipients: []string{"to@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repository.EnqueueTestNotification(ctx); err != nil {
		t.Fatal(err)
	}
	sender := stalledMail{make(chan struct{}), make(chan struct{})}
	worker, err := NewWorker(repository, sender, func(e error) { t.Log(e) })
	if err != nil {
		t.Fatal(err)
	}
	worker.interval = time.Millisecond * 20
	if err = worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer worker.Stop()
	select {
	case <-sender.started:
	case <-time.After(time.Second):
		t.Fatal("sender not called")
	}
	insertHealthEvent(t, database, "healthy", "unhealthy", "closed", "open", "timeout", 900)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		incidents, err := repository.ListIncidents(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(incidents) == 1 && incidents[0].Status == StatusOpen {
			close(sender.release)
			return
		}
		time.Sleep(worker.interval)
	}
	t.Fatal("SMTP blocked incident processing")
}
