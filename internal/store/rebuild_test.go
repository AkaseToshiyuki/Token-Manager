package store

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func TestProviderUpgradePreservesPopulatedReferencesAndGuards(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	old := testMigrationsThrough(t, 14)
	if err = Migrate(ctx, db, old); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
 INSERT INTO backends(id,name,base_url,configured_provider,enabled,revision,created_at,updated_at) VALUES('backend','fixture','http://localhost:8000','vllm',0,1,1,1);
 INSERT INTO backend_credentials VALUES('backend','bearer','00000000000000000000000000000000',1,'aes-256-gcm',zeroblob(12),zeroblob(17),1,1);
 INSERT INTO physical_models(id,backend_id,upstream_model_id,availability,first_seen_at,last_seen_at,metadata_json) VALUES('physical','backend','fixture','available',1,1,'{}');
 INSERT INTO logical_models(id,name,enabled,revision,created_at,updated_at) VALUES('logical','fixture',1,1,1,1);
 INSERT INTO route_targets VALUES('logical','physical',1,100,2,1,1);
 `)
	if err != nil {
		t.Fatal(err)
	}
	inventory := func() map[string]string {
		rows, err := db.Query("SELECT name,sql FROM sqlite_master WHERE type='trigger' ORDER BY name")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		result := map[string]string{}
		for rows.Next() {
			var name, sql string
			if err = rows.Scan(&name, &sql); err != nil {
				t.Fatal(err)
			}
			result[name] = sql
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		return result
	}
	var legacyLimit int
	if err := db.QueryRow("SELECT max_concurrency FROM route_targets WHERE logical_model_id='logical'").Scan(&legacyLimit); err != nil {
		t.Fatal(err)
	}
	before := inventory()
	if err = Migrate(ctx, db, testMigrationMap(t)); err != nil {
		t.Fatal(err)
	}
	after := inventory()
	for name, definition := range before {
		if name == "provider_evidence_canonical_insert_guard" {
			if after[name] == "" {
				t.Fatal("lost canonical guard")
			}
			continue
		}
		if name == "logical_requests_update_guard" {
			if !strings.Contains(after[name], "OLD.attempt_count=1") || !strings.Contains(after[name], "OLD.status IN ('succeeded', 'failed', 'canceled')") {
				t.Fatal("missing immutable terminal or retry guard")
			}
			continue
		}
		// 迁移 0033 有意演进价格方案触发器：update guard 解除归档方案永久
		// 禁改（恢复功能所需）但保留全部不可变边界；delete guard 按"无计费
		// 历史引用才可删"条件化重建。这里断言演进后的语义仍然成立。
		if name == "pricing_plans_update_guard" {
			updated := after[name]
			if updated == "" ||
				strings.Contains(updated, "OLD.status = 'archived'") ||
				!strings.Contains(updated, "NEW.revision <> OLD.revision + 1") ||
				!strings.Contains(updated, "NEW.currency IS NOT OLD.currency") ||
				!strings.Contains(updated, "NEW.created_at IS NOT OLD.created_at") {
				t.Fatal("pricing plan update guard lost immutability or restored archived freeze")
			}
			continue
		}
		if name == "pricing_plans_delete_guard" || name == "pricing_versions_delete_guard" || name == "pricing_model_rates_delete_guard" {
			if after[name] == "" || !strings.Contains(after[name], "billing_ledger") {
				t.Fatalf("pricing delete guard lost billing-history condition: %s", name)
			}
			continue
		}
		if after[name] != definition {
			t.Fatalf("changed or lost trigger %s", name)
		}
	}
	var oldLimit, automatic int
	if err := db.QueryRow("SELECT max_concurrency,auto_concurrency FROM route_targets WHERE logical_model_id='logical'").Scan(&oldLimit, &automatic); err != nil || oldLimit != legacyLimit || automatic != 0 {
		t.Fatalf("migrated route capacity = %d auto=%d: %v", oldLimit, automatic, err)
	}
	for _, table := range []string{"backends", "backend_credentials", "physical_models", "logical_models", "route_targets"} {
		var count int
		if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("lost %s: %d %v", table, count, err)
		}
	}
	var fk, legacy int
	if err = db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("PRAGMA legacy_alter_table").Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if fk != 1 || legacy != 0 {
		t.Fatal("pragmas not restored")
	}
	if _, err = db.Exec("UPDATE backends SET enabled=1 WHERE id='backend'"); err == nil {
		t.Fatal("proof bypass after upgrade")
	}
	if _, err = db.Exec("DELETE FROM backends WHERE id='backend'"); err == nil {
		t.Fatal("FK bypass after upgrade")
	}
	if err = Migrate(ctx, db, testMigrationMap(t)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, inventory()) {
		t.Fatal("rerun changed guards")
	}
}

func TestRebuildForeignKeyFailureRollsBackAndRestoresConnection(t *testing.T) {
	s, err := Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	migrations := testMigrationMap(t)
	name := fmt.Sprintf("%04d_invalid_rebuild.sql", nextMigrationVersion(t, migrations))
	migrations[name] = &fstest.MapFile{Data: []byte(`-- tokenmanager: rebuild-tables
 CREATE TABLE bad_child(id TEXT REFERENCES backends(id)); INSERT INTO bad_child VALUES('missing');`)}
	if err = Migrate(context.Background(), s.DB(), migrations); err == nil {
		t.Fatal("committed broken FK graph")
	}
	var count, fk int
	if err = s.DB().QueryRow("SELECT count(*) FROM sqlite_master WHERE name='bad_child'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if err = s.DB().QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if count != 0 || fk != 1 {
		t.Fatalf("rollback/restoration=%d/%d", count, fk)
	}
}

func TestLegacyAutoConcurrencyMigration(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := Migrate(ctx, db, testMigrationsThrough(t, 29)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO backends(id,name,base_url,configured_provider,enabled,revision,created_at,updated_at)
VALUES('b','backend','http://localhost:8000','vllm',0,1,1,1);
INSERT INTO logical_models(id,name,enabled,revision,created_at,updated_at)
VALUES('active','active',1,1,1,1),('archived','archived',1,1,1,1),('manual','manual',1,1,1,1);
INSERT INTO physical_models(id,backend_id,upstream_model_id,availability,first_seen_at,last_seen_at,metadata_json)
VALUES ('p1','b','one','available',1,1,'{}'),('p2','b','two','available',1,1,'{}');
UPDATE schema_migrations SET applied_at='2026-01-01T00:00:00.000Z' WHERE version=20;
INSERT INTO route_targets(logical_model_id,physical_model_id,enabled,weight,max_concurrency,created_at,updated_at)
VALUES ('active','p1',1,75,1,1,1),('active','p2',1,50,1,1,1),('archived','p1',1,50,1,1,1),
       ('manual','p1',1,75,1,1,1767225600000),('manual','p2',1,50,4,1,1);
UPDATE logical_models SET archived_at=2,enabled=0,revision=2,updated_at=2 WHERE id='archived';`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := Migrate(ctx, db, testMigrationMap(t)); err != nil {
			t.Fatal(err)
		}
	}
	for query, want := range map[string]int{
		"SELECT count(*) FROM route_targets WHERE logical_model_id='active' AND auto_concurrency=1":                2,
		"SELECT revision FROM logical_models WHERE id='active'":                                                    2,
		"SELECT count(*) FROM route_targets WHERE logical_model_id!='active' AND auto_concurrency=1":               0,
		"SELECT revision FROM logical_models WHERE id='manual'":                                                    1,
		"SELECT max_concurrency FROM route_targets WHERE logical_model_id='manual' AND physical_model_id='p2'":     4,
		"SELECT count(*) FROM audit_logs WHERE resource_id='active' AND json_extract(details_json,'$.revision')=2": 1,
	} {
		var got int
		if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %d, want %d: %v", query, got, want, err)
		}
	}
}

func TestRetiredPhysicalModelUpgrade(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	if err = Migrate(ctx, db, testMigrationsThrough(t, 35)); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
 INSERT INTO backends(id,name,base_url,configured_provider,enabled,revision,created_at,updated_at) VALUES('b','fixture','http://localhost:8000','vllm',0,1,1,1);
 INSERT INTO physical_models(id,backend_id,upstream_model_id,availability,first_seen_at,last_seen_at) VALUES('old','b','old','unavailable',1,1),('live','b','live','available',1,1);
 INSERT INTO logical_models(id,name,enabled,revision,created_at,updated_at) VALUES('l','fixture',1,1,1,1);
 INSERT INTO route_targets(logical_model_id,physical_model_id,enabled,weight,max_concurrency,created_at,updated_at) VALUES('l','old',1,100,2,1,1),('l','live',1,100,2,1,1);
 INSERT INTO api_keys(id,name,public_id,priority,status,revision,created_at,updated_at) VALUES('k','fixture','AbCdEfGhIjKlMnOp',3,'active',1,1,1);
 INSERT INTO logical_requests(id,api_key_id,api_key_revision,protocol,endpoint,logical_model_id,priority,status,accepted_at,queued_at) VALUES('r','k',1,'openai','chat_completions','l',1,'queued',1,1);
 INSERT INTO backend_attempts(id,request_id,attempt_index,backend_id,backend_revision,physical_model_id,status,started_at,completed_at) VALUES('a','r',1,'b',1,'old','succeeded',1,2);
 INSERT INTO usage_records VALUES('r','k','l','b','old',23,2,25,'upstream','exact',2,11);`)
	if err != nil {
		t.Fatal(err)
	}
	if err = Migrate(ctx, db, testMigrationMap(t)); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{
		"SELECT count(*) FROM physical_models WHERE id='old'":                         0,
		"SELECT count(*) FROM route_targets WHERE physical_model_id='old'":            0,
		"SELECT count(*) FROM route_targets WHERE physical_model_id='live'":           1,
		"SELECT revision FROM logical_models WHERE id='l'":                            2,
		"SELECT count(*) FROM backend_attempts WHERE physical_model_id='old'":         1,
		"SELECT cached_input_tokens FROM usage_records WHERE physical_model_id='old'": 11,
		"SELECT count(*) FROM pragma_foreign_key_check":                               0,
	} {
		var got int
		if err = db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Fatalf("%s got %d want %d: %v", query, got, want, err)
		}
	}
	for _, stmt := range []string{"DELETE FROM backend_attempts", "DELETE FROM usage_records", "UPDATE usage_records SET cached_input_tokens=0"} {
		if _, err = db.Exec(stmt); err == nil {
			t.Fatalf("missing guard %s", stmt)
		}
	}
}
