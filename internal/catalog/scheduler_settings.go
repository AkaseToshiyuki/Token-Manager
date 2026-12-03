package catalog

import (
	"context"
)

type SchedulerSettings struct {
	Revision     int64 `json:"revision"`
	MaxQueued    int   `json:"max_queued"`
	MaxQueueWork int   `json:"max_queue_work"`
}

func (r *Repository) GetSchedulerSettings(ctx context.Context) (SchedulerSettings, error) {
	var s SchedulerSettings
	err := r.db.QueryRowContext(ctx, "SELECT revision,max_queued,max_queue_work FROM scheduler_settings WHERE singleton=1").Scan(&s.Revision, &s.MaxQueued, &s.MaxQueueWork)
	return s, err
}
func (r *Repository) SaveSchedulerSettings(ctx context.Context, s SchedulerSettings) (SchedulerSettings, error) {
	if s.Revision < 1 || s.MaxQueued < 1 || s.MaxQueued > 4096 || s.MaxQueueWork < 1 || s.MaxQueueWork > 1048576 {
		return SchedulerSettings{}, ErrInvalidInput
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return SchedulerSettings{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE scheduler_settings SET max_queued=?,max_queue_work=?,revision=revision+1 WHERE singleton=1 AND revision=?", s.MaxQueued, s.MaxQueueWork, s.Revision)
	if err != nil {
		return SchedulerSettings{}, err
	}
	if err := requireOneRow(result); err != nil {
		return SchedulerSettings{}, ErrRevisionConflict
	}
	m := auditMetadataFromContext(ctx)
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(actor_admin_id,event_type,outcome,resource_type,resource_id,request_id,remote_addr,created_at) VALUES(NULLIF(?,''),'scheduler.update','success','settings','scheduler',?,?,?)`, m.ActorAdminID, m.RequestID, m.RemoteAddr, r.now().UTC().UnixMilli())
	if err != nil {
		return SchedulerSettings{}, err
	}
	if err = tx.Commit(); err != nil {
		return SchedulerSettings{}, err
	}
	s.Revision++
	return s, nil
}
