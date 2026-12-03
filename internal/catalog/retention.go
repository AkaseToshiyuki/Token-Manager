package catalog

import "context"

type StatisticsRetention struct {
	Revision int64 `json:"revision"`
	Days     int   `json:"days"`
}

func (r *Repository) StatisticsRetention(ctx context.Context) (StatisticsRetention, error) {
	var v StatisticsRetention
	err := r.db.QueryRowContext(ctx, `SELECT revision,days FROM statistics_retention WHERE singleton=1`).Scan(&v.Revision, &v.Days)
	return v, err
}
func (r *Repository) SaveStatisticsRetention(ctx context.Context, v StatisticsRetention) (StatisticsRetention, error) {
	if v.Revision < 1 || v.Days < 0 || v.Days > 3650 {
		return v, ErrInvalidInput
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return v, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE statistics_retention SET days=?,revision=revision+1 WHERE singleton=1 AND revision=?`, v.Days, v.Revision)
	if err != nil {
		return v, err
	}
	if err = requireOneRow(res); err != nil {
		return v, ErrRevisionConflict
	}
	m := auditMetadataFromContext(ctx)
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(actor_admin_id,event_type,outcome,resource_type,resource_id,request_id,remote_addr,details_json,created_at) VALUES(NULLIF(?,''),'statistics.retention','success','settings','retention',?,?,json_object('days',?,'revision',?),?)`, m.ActorAdminID, m.RequestID, m.RemoteAddr, v.Days, v.Revision+1, r.now().UnixMilli())
	if err != nil {
		return v, err
	}
	v.Revision++
	return v, tx.Commit()
}
