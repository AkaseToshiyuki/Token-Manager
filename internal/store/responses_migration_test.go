package store

import (
	"context"
	"database/sql"
	"testing"
)

func TestResponsesMigrationPreservesAttemptsUsageAndReservations(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	old := testMigrationMap(t)
	delete(old, "0018_responses_endpoint.sql")
	if _, err = db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	if err = Migrate(ctx, db, old); err != nil {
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
`)
	if err != nil {
		t.Fatal(err)
	}
	if err = Migrate(ctx, db, testMigrationMap(t)); err != nil {
		t.Fatal(err)
	}
	var reserved, charged, total int
	err = db.QueryRow(`SELECT r.quota_reserved_tokens,r.quota_charge_tokens,u.total_tokens FROM logical_requests r JOIN backend_attempts a ON a.request_id=r.id JOIN usage_records u ON u.request_id=r.id WHERE r.endpoint='chat_completions' AND r.finalization_digest=zeroblob(32)`).Scan(&reserved, &charged, &total)
	if err != nil || reserved != 80 || charged != 7 || total != 7 {
		t.Fatalf("historical rows %d/%d/%d, %v", reserved, charged, total, err)
	}
	if _, err = db.Exec(`UPDATE logical_requests SET endpoint='responses' WHERE id='r'`); err == nil {
		t.Fatal("historical endpoint changed")
	}
	if _, err = db.Exec(`INSERT INTO logical_requests(id,api_key_id,api_key_revision,protocol,endpoint,logical_model_id,priority,status,accepted_at,queued_at) VALUES('new','k',1,'openai','responses','m',1,'queued',2,2)`); err != nil {
		t.Fatal(err)
	}
}
