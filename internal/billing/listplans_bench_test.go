package billing

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

// 0.2.10 性能审计基准：计费页轮询 ListPlans 的版本装配为每方案一次
// 索引查询（N+1 形态），量化其绝对成本以判定是否有修复必要。
func BenchmarkListPlansWithVersions(b *testing.B) {
	database, err := store.Open(context.Background(), filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer database.Close()
	db := database.DB()
	if _, err := db.Exec(`INSERT INTO admin_users(id, username, display_name, role, password_hash, active, password_changed_at, created_at, updated_at)
        VALUES ('owner-1','owner','Owner','owner','hash',1,1,1,1)`); err != nil {
		b.Fatal(err)
	}
	const plans = 50
	const versionsPerPlan = 3
	if _, err := db.Exec(`INSERT INTO pricing_plans(id, name, currency, status, revision, created_at, updated_at)
    WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i < ?)
    SELECT 'plan-'||i, 'Plan '||i, 'CNY', 'active', 1, 1, 1 FROM seq`, plans); err != nil {
		b.Fatal(err)
	}
	for planIndex := 1; planIndex <= plans; planIndex++ {
		planID := fmt.Sprintf("plan-%d", planIndex)
		for version := 1; version <= versionsPerPlan; version++ {
			if _, err := db.Exec(`INSERT INTO pricing_versions(id, plan_id, version, allow_estimated, default_input_rate, default_output_rate, created_at)
            VALUES (?, ?, ?, 0, 100, 200, 1)`,
				fmt.Sprintf("pv-%d-%d", planIndex, version), planID, version); err != nil {
				b.Fatal(err)
			}
		}
	}
	repository, err := NewRepository(db)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := repository.ListPlans(context.Background()); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := repository.ListPlans(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}
