package store

import (
	"context"
	"database/sql"
	"testing"
)

func TestQuotaMigrationPreservesLegacyTerminalRowsAndAddsBudgetGuard(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	old := testMigrationMap(t)
	delete(old, "0017_quota_budgets.sql")
	delete(old, "0018_responses_endpoint.sql")
	if err := Migrate(ctx, db, old); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`INSERT INTO api_keys(id,name,public_id,priority,status,revision,created_at,updated_at) VALUES('key','Synthetic','AbCdEfGhIjKlMnOp',3,'active',1,1,1)`,
		`INSERT INTO logical_models(id,name,enabled,revision,created_at,updated_at) VALUES('model','synthetic',0,1,1,1)`,
		`INSERT INTO logical_requests(id,api_key_id,api_key_revision,protocol,endpoint,logical_model_id,priority,status,accepted_at,queued_at,completed_at,http_status,error_code,finalization_digest) VALUES('unknown','key',1,'openai','chat_completions','model',3,'canceled',1,1,2,499,'client_canceled',zeroblob(32))`,
		`INSERT INTO logical_requests(id,api_key_id,api_key_revision,protocol,endpoint,logical_model_id,priority,status,accepted_at,queued_at,completed_at,http_status,error_code,finalization_digest,input_tokens,output_tokens,total_tokens,usage_source,usage_accuracy) VALUES('known','key',1,'openai','chat_completions','model',3,'canceled',1,1,2,499,'client_canceled',zeroblob(32),2,1,3,'upstream','exact')`,
		`INSERT INTO logical_requests(id,api_key_id,api_key_revision,protocol,endpoint,logical_model_id,priority,status,accepted_at,queued_at) VALUES('active','key',1,'openai','chat_completions','model',3,'queued',1,1)`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, db, testMigrationMap(t)); err != nil {
		t.Fatal(err)
	}
	var rows, tokens int64
	if err := db.QueryRow(`SELECT COUNT(*), SUM(COALESCE(quota_charge_tokens,total_tokens,quota_reserved_tokens)) FROM logical_requests`).Scan(&rows, &tokens); err != nil || rows != 3 || tokens != 3 {
		t.Fatalf("legacy baseline=%d/%d err=%v", rows, tokens, err)
	}
	if _, err := db.Exec(`UPDATE logical_requests SET status='failed',completed_at=2,http_status=500,error_code='internal_error',finalization_digest=zeroblob(32),quota_reserved_tokens=80 WHERE id='active'`); err == nil {
		t.Fatal("modified immutable budget during finalization")
	}
	if _, err := db.Exec(`UPDATE logical_requests SET quota_charge_tokens=0 WHERE id='known'`); err == nil {
		t.Fatal("rewrote legacy terminal row")
	}
}
