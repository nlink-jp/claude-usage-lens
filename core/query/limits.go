package query

import (
	"fmt"
	"time"

	"github.com/nlink-jp/claude-usage-lens/core/limits"
	"github.com/nlink-jp/claude-usage-lens/core/model"
	"github.com/nlink-jp/claude-usage-lens/core/store"
)

// LimitRecords is the part of a store that the weekly quota needs.
type LimitRecords interface {
	Records
	Calibrations(window string) ([]model.Calibration, error)
	LimitEvents(since, until int64) ([]model.LimitEvent, error)
}

// LimitEvent is the wire form of a stored rate-limit event.
type LimitEvent struct {
	UUID       string    `json:"uuid"`
	Timestamp  time.Time `json:"timestamp"`
	Source     string    `json:"source"`
	SessionID  string    `json:"session_id"`
	Status     int       `json:"status"`
	Message    string    `json:"message,omitempty"`
	RateLimits string    `json:"rate_limits_json,omitempty"`
}

// Limits is what `limits --json` emits. Calibrated=false (with no status) means
// "no usable calibration yet" — the GUI falls back to its assumed budget on
// that signal, so absence is a state, not an error.
type Limits struct {
	Calibrated bool           `json:"calibrated"`
	Reason     string         `json:"reason,omitempty"` // why not calibrated
	Status     *limits.Status `json:"status,omitempty"`
	Events     []LimitEvent   `json:"limit_events_in_window,omitempty"`
}

// consumptionBetween sums store records over [since, until] (unix seconds) on
// both budget bases. All sources count — the subscription window covers Code
// and Cowork alike.
func consumptionBetween(st Records, since, until int64) (limits.Consumption, error) {
	recs, err := st.Query(store.Filter{Since: since, Until: until})
	var c limits.Consumption
	for _, r := range recs {
		c.Add(r)
	}
	return c, err
}

// CalibrationConsumption measures the calibration's own anchor span:
// [window start, observed-at].
func CalibrationConsumption(st Records, c model.Calibration, period time.Duration) (limits.Consumption, error) {
	start, _ := limits.CalibrationWindow(c, period)
	return consumptionBetween(st, start.Unix(), c.ObservedAt.Unix())
}

// WeeklyLimits assembles the calibrated view: the newest weekly calibration
// that can derive a cap wins; older ones are only a fallback when the newest
// window had no visible consumption.
func WeeklyLimits(st LimitRecords, now time.Time) (Limits, error) {
	cals, err := st.Calibrations(limits.WindowWeekly)
	if err != nil {
		return Limits{}, err
	}
	if len(cals) == 0 {
		return Limits{Calibrated: false, Reason: "no calibration recorded"}, nil
	}

	var lastErr error
	for _, cal := range cals {
		period, err := limits.Period(cal.Window)
		if err != nil {
			lastErr = err
			continue
		}
		calCons, err := CalibrationConsumption(st, cal, period)
		if err != nil {
			return Limits{}, err
		}
		winStart, _ := limits.CurrentWindow(cal.ResetsAt, period, now)
		current, err := consumptionBetween(st, winStart.Unix(), now.Unix())
		if err != nil {
			return Limits{}, err
		}
		status, err := limits.BuildStatus(cal, calCons, current, now)
		if err != nil {
			lastErr = err
			continue
		}

		evs, err := st.LimitEvents(winStart.Unix(), 0)
		if err != nil {
			return Limits{}, err
		}
		events := make([]LimitEvent, 0, len(evs))
		for _, e := range evs {
			events = append(events, LimitEvent{
				UUID: e.UUID, Timestamp: e.Timestamp, Source: string(e.Source),
				SessionID: e.SessionID, Status: e.Status, Message: e.Message,
				RateLimits: e.RateLimitsJSON,
			})
		}
		return Limits{Calibrated: true, Status: &status, Events: events}, nil
	}
	return Limits{Calibrated: false, Reason: fmt.Sprintf("no usable calibration: %v", lastErr)}, nil
}
