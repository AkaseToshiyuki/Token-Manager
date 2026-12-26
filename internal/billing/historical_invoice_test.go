package billing

import (
	"context"
	"database/sql"
	"testing"
	"testing/fstest"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
	"github.com/AkaseToshiyuki/TokenManager/migrations"
)

func TestHistoricalInvoiceRatesAfterCacheMigration(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	old := fstest.MapFS{}
	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() >= "0032_" {
			continue
		}
		data, err := migrations.FS.ReadFile(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		old[entry.Name()] = &fstest.MapFile{Data: data}
	}
	if _, err = db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	if err = store.Migrate(ctx, db, old); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
INSERT INTO api_keys(id,name,public_id,priority,status,revision,created_at,updated_at) VALUES('k','fixture','AbCdEfGhIjKlMnOp',3,'active',1,1,1);
INSERT INTO logical_models(id,name,enabled,revision,created_at,updated_at) VALUES('m','fixture',0,1,1,1);
INSERT INTO backends(id,name,base_url,configured_provider,enabled,revision,created_at,updated_at) VALUES('b','fixture','http://localhost:8000','vllm',0,1,1,1);
INSERT INTO physical_models(id,backend_id,upstream_model_id,availability,first_seen_at,last_seen_at) VALUES('p','b','fixture','available',1,1);
INSERT INTO logical_requests(id,api_key_id,api_key_revision,protocol,endpoint,logical_model_id,priority,status,accepted_at,queued_at,completed_at,http_status,attempt_count,input_tokens,output_tokens,total_tokens,usage_source,usage_accuracy,finalization_digest,quota_reserved_tokens,quota_charge_tokens)
VALUES('r','k',1,'openai','chat_completions','m',3,'succeeded',1,1,2,200,1,3,4,7,'upstream','exact',zeroblob(32),80,7);
INSERT INTO backend_attempts(id,request_id,attempt_index,backend_id,backend_revision,physical_model_id,status,started_at,completed_at) VALUES('a','r',1,'b',1,'p','succeeded',1,2);
INSERT INTO usage_records VALUES('r','k','m','b','p',3,4,7,'upstream','exact',2);
INSERT INTO admin_users VALUES ('admin','admin','admin','owner','fixture',1,1,1,1);
INSERT INTO pricing_plans(id,name,currency,status,revision,created_at,updated_at) VALUES ('plan','P','CNY','active',1,1,1);
INSERT INTO pricing_versions(id,plan_id,version,allow_estimated,default_input_rate,default_output_rate,created_at) VALUES ('v','plan',1,0,1000000,2000000,1);
INSERT INTO price_assignments(id,api_key_id,pricing_version_id,valid_from,created_at) VALUES ('assignment','k','v',1,1);
INSERT INTO billing_ledger VALUES ('r','k','m','v','assignment','CNY','exact',3,4,7,1000000,2000000,3,8,11,2);
INSERT INTO invoices VALUES('i','k','fixture','fixture','CNY',1,10,'draft',0,0,0,0,0,0,0,'admin',11,NULL);
INSERT INTO invoice_items VALUES ('i','r','m','fixture','v','P',1,'exact',3,4,7,1000000,2000000,3,8,11,2);
UPDATE invoices SET status='finalized', request_count=1, input_tokens=3,output_tokens=4,total_tokens=7,input_amount=3,output_amount=8,total_amount=11,finalized_at=11 WHERE id='i';
`)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	repo, err := NewRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	invoice, err := repo.GetInvoice(ctx, "i")
	if err != nil {
		t.Fatal(err)
	}
	if invoice.TotalAmount != 11 || len(invoice.Lines) != 1 {
		t.Fatalf("invoice=%+v", invoice)
	}
	line := invoice.Lines[0]
	if line.InputRate != 1_000_000_000 || line.OutputRate != 2_000_000_000 || line.CachedInputRate != nil || line.InputAmount != 3 || line.OutputAmount != 8 || line.TotalAmount != 11 {
		t.Fatalf("line=%+v", line)
	}
	var input, output int64
	if err = db.QueryRow("SELECT input_rate,output_rate FROM invoice_items WHERE request_id='r'").Scan(&input, &output); err != nil {
		t.Fatal(err)
	}
	if input != 1_000_000 || output != 2_000_000 {
		t.Fatalf("historical rates modified %d/%d", input, output)
	}
}
