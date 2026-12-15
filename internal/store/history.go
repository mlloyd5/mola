package store

import (
	"context"
	"encoding/json"
)

type Change struct {
	Generation int    `json:"generation"`
	Previous   string `json:"previous"`
	Accepted   string `json:"accepted"`
	Action     string `json:"action"`
	At         string `json:"at"`
}
type Measurement struct {
	Attempt string          `json:"attempt"`
	Score   float64         `json:"median"`
	Samples json.RawMessage `json:"samples"`
	At      string          `json:"at"`
}
type History struct {
	Reviews      []Review      `json:"reviews,omitempty"`
	Experiment   Experiment    `json:"experiment"`
	Changes      []Change      `json:"changes"`
	Measurements []Measurement `json:"measurements"`
}

// First observation wins, including on concurrent seed measurements and retries.
func (s *Store) SaveMeasurement(ctx context.Context, name, id string, median float64, samples []float64) (float64, error) {
	b, err := json.Marshal(samples)
	if err != nil {
		return 0, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO measurements VALUES(?,?,?,?,?) ON CONFLICT DO NOTHING`, name, id, median, string(b), now())
	if err != nil {
		return 0, err
	}
	err = s.db.QueryRowContext(ctx, "SELECT score FROM measurements WHERE experiment=? AND attempt=?", name, id).Scan(&median)
	return median, err
}

func (s *Store) SampleRange(ctx context.Context, name, attempt string) (float64, float64, error) {
	var lo, hi float64
	err := s.db.QueryRowContext(ctx, `SELECT min(value),max(value) FROM measurements,json_each(measurements.samples)
 WHERE experiment=? AND attempt=?`, name, attempt).Scan(&lo, &hi)
	return lo, hi, err
}

func (s *Store) History(ctx context.Context, name string) (History, error) {
	var h History
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return h, err
	}
	defer tx.Rollback()
	h.Experiment, err = scanExperiment(tx.QueryRowContext(ctx, experimentQuery+" WHERE e.name=?", name))
	if err != nil {
		return h, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT generation,previous,accepted,action,created_at FROM baseline_history WHERE experiment=? ORDER BY generation", name)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var c Change
		if err = rows.Scan(&c.Generation, &c.Previous, &c.Accepted, &c.Action, &c.At); err != nil {
			return h, err
		}
		h.Changes = append(h.Changes, c)
	}
	if err = rows.Err(); err != nil {
		return h, err
	}
	rows, err = tx.QueryContext(ctx, "SELECT attempt,score,samples,created_at FROM measurements WHERE experiment=? ORDER BY rowid", name)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Measurement
		var samples string
		if err = rows.Scan(&m.Attempt, &m.Score, &samples, &m.At); err != nil {
			return h, err
		}
		m.Samples = json.RawMessage(samples)
		h.Measurements = append(h.Measurements, m)
	}
	if err = rows.Err(); err != nil {
		return h, err
	}
	h.Reviews, err = reviews(ctx, tx, "a.experiment=?", name)
	return h, err
}
