package apikey

import "context"

type PrefixSettings struct {
	Prefix   string `json:"prefix"`
	Revision int64  `json:"revision"`
}

func readPrefixSettings(ctx context.Context, q rowQuerier) (PrefixSettings, error) {
	var s PrefixSettings
	err := q.QueryRowContext(ctx, "SELECT prefix,revision FROM api_key_settings WHERE singleton=1").Scan(&s.Prefix, &s.Revision)
	return s, err
}
func (r *Repository) PrefixSettings(ctx context.Context) (PrefixSettings, error) {
	return readPrefixSettings(ctx, r.db)
}
func (r *Repository) SavePrefixSettings(ctx context.Context, s PrefixSettings) (PrefixSettings, error) {
	if !validPrefix(s.Prefix) || s.Revision < 1 {
		return PrefixSettings{}, ErrInvalidInput
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return PrefixSettings{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE api_key_settings SET prefix=?,revision=revision+1 WHERE singleton=1 AND revision=?", s.Prefix, s.Revision)
	if err != nil {
		return PrefixSettings{}, err
	}
	if err = requireOneRow(res); err != nil {
		return PrefixSettings{}, ErrRevisionConflict
	}
	s.Revision++
	if err = appendAudit(ctx, tx, "settings", "", "update", s.Revision, []string{"prefix"}, r.now().UTC().UnixMilli()); err != nil {
		return PrefixSettings{}, err
	}
	return s, tx.Commit()
}
