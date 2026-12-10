package catalog

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

// 0.2.10 性能审计基准：管理员轮询链路中每秒执行一次的
// PerformanceResources 查询，随 usage_records 历史规模的增长必须保持
// 有界（时间范围走索引，成本只与最近一分钟的行数相关，与表大小无关）。
func BenchmarkPerformanceResourcesWithHistory(b *testing.B) {
	database, err := store.Open(context.Background(), filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer database.Close()
	db := database.DB()
	seed := []string{
		`INSERT INTO admin_users(id, username, display_name, role, password_hash, active, password_changed_at, created_at, updated_at)
         VALUES ('owner-1','owner','Owner','owner','hash',1,1,1,1)`,
		`INSERT INTO backends(id, name, base_url, configured_provider, enabled, revision, created_at, updated_at)
         VALUES ('backend-1','B1','http://127.0.0.1:8000','auto',0,1,1,1)`,
		`INSERT INTO physical_models(id, backend_id, upstream_model_id, availability, first_seen_at, last_seen_at)
         VALUES ('physical-1','backend-1','m1','available',1,1)`,
		`INSERT INTO logical_models(id, name, enabled, revision, created_at, updated_at, archived_at)
         VALUES ('logical-1','chat',1,1,1,1,NULL)`,
		`INSERT INTO route_targets(logical_model_id, physical_model_id, enabled, created_at, updated_at)
         SELECT 'logical-1','physical-1',1,1,1
         WHERE NOT EXISTS (SELECT 1 FROM route_targets WHERE logical_model_id='logical-1' AND physical_model_id='physical-1')`,
		`INSERT INTO api_keys(id, name, public_id, priority, status, revision, created_at, updated_at)
         VALUES ('key-1','Agent','AbCdEfGhIjKlMnOp',3,'active',1,1,1)`,
	}
	for _, statement := range seed {
		if _, err := db.Exec(statement); err != nil {
			b.Fatal(err)
		}
	}
	// 10 万行历史用量（30 天），最近一分钟内 60 行。
	const historyRows = 100_000
	const nowMillis = int64(1_800_000_000_000)
	if _, err := db.Exec(`INSERT INTO logical_requests(
        id, api_key_id, api_key_revision, protocol, endpoint, logical_model_id,
        priority, status, accepted_at, queued_at, completed_at, http_status, finalization_digest)
    WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i < ?)
    SELECT 'lr-'||i, 'key-1', 1, 'openai', 'chat_completions', 'logical-1',
        5, 'succeeded', 1, 1, 2, 200, zeroblob(32) FROM seq`, historyRows); err != nil {
		b.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO usage_records(
        request_id, api_key_id, logical_model_id, backend_id, physical_model_id,
        input_tokens, output_tokens, total_tokens, source, accuracy, recorded_at)
    WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i < ?)
    SELECT 'lr-'||i, 'key-1', 'logical-1', 'backend-1', 'physical-1',
        100, 200, 300, 'upstream', 'exact',
        CASE WHEN i <= 60 THEN ? - (i-1)*1000 ELSE ? % (? - 60) END
    FROM seq`, historyRows, nowMillis, nowMillis-60_000, historyRows); err != nil {
		b.Fatal(err)
	}
	repository, err := NewRepository(db, make([]byte, 32))
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	now := time.UnixMilli(nowMillis)
	// 对照组：删除 recorded_at 索引，量化索引价值（需重建后还原）。
	b.Run("with_index", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := repository.PerformanceResources(ctx, now); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("without_recorded_at_index", func(b *testing.B) {
		if _, err := db.Exec(`DROP INDEX IF EXISTS usage_records_recorded_at_idx`); err != nil {
			b.Fatal(err)
		}
		defer func() {
			if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS usage_records_recorded_at_idx ON usage_records(recorded_at)`); err != nil {
				b.Fatal(err)
			}
		}()
		for i := 0; i < b.N; i++ {
			if _, err := repository.PerformanceResources(ctx, now); err != nil {
				b.Fatal(err)
			}
		}
	})
	fmt.Println("rows:", historyRows)
}
