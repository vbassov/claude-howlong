// Package score measures what a worker really did after an estimate and scores the estimate: window rules, the report,
// manual corrections and the Stop hook.
package score

import (
	"encoding/json"

	"claude-howlong/internal/estimate"
	"claude-howlong/internal/store"
)

func ptr(v float64) *float64 { return &v }

func statusOf(r estimate.Scored) string {
	if r.Status == "" {
		return "final"
	}
	return r.Status
}

// StoreRow writes one scored row, replacing an earlier row of the same estimate (the row moves to the end of the
// order, as the newest). A row marked invalid by hand stays invalid. It is one transaction: sessions that stop at
// the same time cannot lose each other's rows.
func StoreRow(row estimate.Scored) (estimate.Scored, error) {
	db, err := store.Open()
	if err != nil {
		return row, err
	}
	err = db.UpdateActuals(func(a *store.ActualRows) error {
		status, data, ok, err := a.Get(row.EstimateID)
		if err != nil {
			return err
		}
		if ok && status == "invalid" {
			var old estimate.Scored
			_ = json.Unmarshal(data, &old)
			row.Status, row.InvalidReason = "invalid", old.InvalidReason
		}
		b, err := json.Marshal(row)
		if err != nil {
			return err
		}
		return a.Put(row.EstimateID, statusOf(row), b)
	})
	return row, err
}

// StoreUnscored keeps an estimate no window can measure, with its reason, so it is neither scored again nor
// learned from.
func StoreUnscored(est estimate.Record, session, reason string) (estimate.Scored, error) {
	return StoreRow(estimate.Scored{EstimateID: est.ID, Session: session, Task: est.Task, TaskType: taskType(est),
		P10: est.P10, P50: est.P50, P90: est.P90, RawP10: ptr(rawOf(est, est.RawP10, est.P10)), RawP50: ptr(rawOf(est, est.RawP50, est.P50)),
		RawP90: ptr(rawOf(est, est.RawP90, est.P90)), Status: "unscored", Reason: reason})
}

// Invalidate marks rows as measured wrongly. Their numbers stay for the record; the self-correction, the track
// record and the report leave them out, and the hook never scores them again. It returns which ids were known.
func Invalidate(ids []string, reason string) (map[string]bool, error) {
	known := map[string]bool{}
	db, err := store.Open()
	if err != nil {
		return known, err
	}
	err = db.UpdateActuals(func(a *store.ActualRows) error {
		for _, id := range ids {
			_, data, ok, err := a.Get(id)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			var fields map[string]any // edit the stored fields as they are: nothing the row carries is dropped
			if err := json.Unmarshal(data, &fields); err != nil {
				return err
			}
			fields["status"], fields["invalid_reason"] = "invalid", reason
			b, err := json.Marshal(fields)
			if err != nil {
				return err
			}
			if err := a.Set(id, "invalid", b); err != nil {
				return err
			}
			known[id] = true
		}
		return nil
	})
	return known, err
}

func taskType(est estimate.Record) string {
	if est.TaskType == "" {
		return "other"
	}
	return est.TaskType
}

// rawOf is the model's own number of an estimate (rows from before corrections only have the shown one).
func rawOf(est estimate.Record, raw, shown float64) float64 {
	if raw != 0 {
		return raw
	}
	return shown
}
