package catalog

import (
	"context"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

type SchedulerSettings struct {
	Policy       *scheduler.QueuePolicy `json:"queue_policy"`
	Revision     int64                  `json:"revision"`
	MaxQueued    int                    `json:"max_queued"`
	MaxQueueWork int                    `json:"max_queue_work"`
}

func (r *Repository) GetSchedulerSettings(ctx context.Context) (SchedulerSettings, error) {
	s := SchedulerSettings{Policy: new(scheduler.QueuePolicy)}
	p := s.Policy
	err := r.db.QueryRowContext(ctx, "SELECT revision,max_queued,max_queue_work,queue_on_key_limit,max_per_key,timeout_seconds,update_seconds,heartbeat_seconds,show_eta FROM scheduler_settings WHERE singleton=1").Scan(&s.Revision, &s.MaxQueued, &s.MaxQueueWork, &p.QueueOnKeyLimit, &p.MaxPerKey, &p.TimeoutSeconds, &p.UpdateSeconds, &p.HeartbeatSeconds, &p.ShowETA)
	return s, err
}
func (r *Repository) SaveSchedulerSettings(ctx context.Context, s SchedulerSettings) (SchedulerSettings, error) {
	if s.Revision < 1 || s.MaxQueued < 1 || s.MaxQueued > 4096 || s.MaxQueueWork < 1 || s.MaxQueueWork > 1048576 {
		return SchedulerSettings{}, ErrInvalidInput
	}
	// Older management clients only update the global caps. The revision
	// check below also protects the policy read from concurrent edits.
	if s.Policy == nil {
		current, err := r.GetSchedulerSettings(ctx)
		if err != nil {
			return SchedulerSettings{}, err
		}
		s.Policy = current.Policy
	}
	p := s.Policy
	if !p.Valid() {
		return SchedulerSettings{}, ErrInvalidInput
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return SchedulerSettings{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE scheduler_settings SET max_queued=?,max_queue_work=?,queue_on_key_limit=?,max_per_key=?,timeout_seconds=?,update_seconds=?,heartbeat_seconds=?,show_eta=?,revision=revision+1 WHERE singleton=1 AND revision=?", s.MaxQueued, s.MaxQueueWork, p.QueueOnKeyLimit, p.MaxPerKey, p.TimeoutSeconds, p.UpdateSeconds, p.HeartbeatSeconds, p.ShowETA, s.Revision)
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
