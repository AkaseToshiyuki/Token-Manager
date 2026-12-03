package alerts

import (
	"context"
	"database/sql"
)

type ThresholdRule struct {
	Revision        int64 `json:"revision"`
	Enabled         bool  `json:"enabled"`
	Failures        int   `json:"failures"`
	Successes       int   `json:"successes"`
	DurationSeconds int64 `json:"duration_seconds"`
	CooldownSeconds int64 `json:"cooldown_seconds"`
}

func (r *Repository) ThresholdRule(ctx context.Context) (ThresholdRule, error) {
	var s ThresholdRule
	err := r.db.QueryRowContext(ctx, `SELECT revision,enabled,failures,successes,duration_seconds,cooldown_seconds FROM alert_threshold_rules ORDER BY revision DESC LIMIT 1`).Scan(&s.Revision, &s.Enabled, &s.Failures, &s.Successes, &s.DurationSeconds, &s.CooldownSeconds)
	return s, err
}

func (r *Repository) SaveThresholdRule(ctx context.Context, s ThresholdRule) (ThresholdRule, error) {
	meta, err := requiredAuditMetadata(ctx)
	if err != nil {
		return s, err
	}
	if s.Revision < 1 || s.Failures < 1 || s.Failures > 100 || s.Successes < 1 || s.Successes > 100 || s.DurationSeconds < 0 || s.DurationSeconds > 86400 || s.CooldownSeconds < 0 || s.CooldownSeconds > 86400 {
		return s, ErrInvalidInput
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return s, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO alert_threshold_rules SELECT revision+1,?,?,?,?,? FROM alert_threshold_rules WHERE revision=? AND revision=(SELECT MAX(revision) FROM alert_threshold_rules)`, s.Enabled, s.Failures, s.Successes, s.DurationSeconds, s.CooldownSeconds, s.Revision)
	if err != nil {
		return s, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return s, ErrRevisionConflict
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(actor_admin_id,event_type,outcome,resource_type,resource_id,request_id,remote_addr,created_at) VALUES(?,'alerts.rule.update','success','settings','health',?,?,?)`, meta.ActorAdminID, meta.RequestID, meta.RemoteAddr, r.now().UnixMilli())
	if err != nil {
		return s, err
	}
	s.Revision++
	return s, tx.Commit()
}

func applyObservation(ctx context.Context, tx *sql.Tx, event healthEvent) error {
	if event.healthState == "disabled" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM alert_threshold_streaks WHERE backend_id=?`, event.backendID); err != nil {
			return err
		}
		return reconcileHealthEvent(ctx, tx, event)
	}
	failing := event.reasonCode != "probe_ok"
	var n int
	var since int64
	err := tx.QueryRowContext(ctx, `INSERT INTO alert_threshold_streaks(backend_id,rule_revision,backend_revision,failing,observations,since) VALUES(?,?,?,?,1,?)
 ON CONFLICT(backend_id) DO UPDATE SET rule_revision=excluded.rule_revision, backend_revision=excluded.backend_revision,failing=excluded.failing,
 observations=CASE WHEN rule_revision=excluded.rule_revision AND backend_revision=excluded.backend_revision AND failing=excluded.failing THEN MIN(observations+1,100) ELSE 1 END,
 since=CASE WHEN rule_revision=excluded.rule_revision AND backend_revision=excluded.backend_revision AND failing=excluded.failing THEN since ELSE excluded.since END
 RETURNING observations,since`, event.backendID, event.ruleRevision, event.backendRevision, failing, event.observedAt).Scan(&n, &since)
	if err != nil {
		return err
	}
	var r ThresholdRule
	err = tx.QueryRowContext(ctx, `SELECT failures,successes,duration_seconds,cooldown_seconds FROM alert_threshold_rules WHERE revision=?`, event.ruleRevision).Scan(&r.Failures, &r.Successes, &r.DurationSeconds, &r.CooldownSeconds)
	if err != nil {
		return err
	}
	if !failing {
		if n < r.Successes {
			return nil
		}
		event.healthState = "healthy"
		event.circuitState = "closed"
	} else {
		if n < r.Failures || event.observedAt-since < 1000*r.DurationSeconds {
			return nil
		}
		var suppressed bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM alert_incidents WHERE resource_id=? AND status IN ('open','acknowledged')) OR EXISTS(SELECT 1 FROM alert_incidents WHERE resource_id=? AND status='resolved' AND resolved_at>?)`, event.backendID, event.backendID, event.observedAt-1000*r.CooldownSeconds).Scan(&suppressed)
		if err != nil || suppressed {
			return err
		}
		event.healthState = "unhealthy"
	}
	return reconcileHealthEvent(ctx, tx, event)
}
