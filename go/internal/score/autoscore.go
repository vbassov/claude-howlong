package score

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/estimate"
	"claude-howlong/internal/model"
	"claude-howlong/internal/notify"
	"claude-howlong/internal/rates"
	"claude-howlong/internal/store"
)

// The Stop hook: scores the estimates of a session after every Claude turn, silently. An estimate's window ends at
// the user's next message after the work started (a new request), or where the next estimate for the same worker
// begins. Work done by a background agent is measured on that agent's own transcript; an estimate no window can
// measure is stored as unscored with its reason. A window still running is stored as "open" and updated in place;
// once it closes the score is final and never redone.
const (
	WindowSeconds        = 24 * 3600 // estimates older than this are no longer looked for in a session
	RecalibrateDays      = 1         // a daily refresh keeps new sessions (a new model, effort or command) in the rates
	CalibrateLockSeconds = 900.0     // another session's calibration younger than this is still running
	QuietSeconds         = 1800.0    // a session silent this long will not close an open window by itself
)

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func now0(now float64) float64 {
	if now == 0 {
		return float64(time.Now().UnixNano()) / 1e9
	}
	return now
}

// SessionText is the text of a session transcript plus its subagent transcripts (where the estimator agent runs).
func SessionText(transcript string) []byte {
	parts := [][]byte{}
	if data, err := os.ReadFile(transcript); err == nil {
		parts = append(parts, data)
	}
	for _, sub := range subagentFiles(transcript) {
		if data, err := os.ReadFile(sub); err == nil {
			parts = append(parts, data)
		}
	}
	return bytes.Join(parts, []byte("\n"))
}

// EstimatesInSession lists the estimates (made in the last maxAge seconds; <= 0 means any age) whose id shows up in
// the session, oldest first.
func EstimatesInSession(transcript string, now, maxAge float64) []estimate.Record {
	var recent []estimate.Record
	for _, e := range estimate.LoadEstimates() {
		if maxAge <= 0 || now-e.TS <= maxAge {
			recent = append(recent, e)
		}
	}
	if len(recent) == 0 {
		return nil
	}
	text := SessionText(transcript)
	var out []estimate.Record
	for _, e := range recent {
		if bytes.Contains(text, []byte(e.ID)) {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS < out[j].TS })
	return out
}

// Statuses maps every scored estimate id to its row status ("final" for rows from before statuses).
func Statuses() map[string]string {
	if db, err := store.Open(); err == nil {
		if m, err := db.ActualStatuses(); err == nil {
			return m
		}
	}
	return map[string]string{}
}

func settled(status string) bool {
	return status == "final" || status == "unscored" || status == "invalid"
}

// ScoreWindow scores one estimate on the window ResolveWindow picks. It returns the stored row, or nil.
func ScoreWindow(est estimate.Record, transcript string, now, nextTS float64, forceClosed bool) (*estimate.Scored, error) {
	win := ResolveWindow(est, transcript, now, nextTS, inf, forceClosed)
	switch win.Kind {
	case "none":
		return nil, nil
	case "unscored":
		if !win.Final {
			return nil, nil
		}
		row, err := StoreUnscored(est, transcript, win.Reason)
		return &row, err
	}
	status := "open"
	if win.Closed {
		status = "final"
	}
	row, err := ScoreAndLog(io.Discard, est, transcript, true, win.Until, win.Events, win.Side, status, win.Kind)
	return &row, err
}

// ScoreSession scores the recent estimates of a session that have no settled score yet and returns the stored rows.
// only and rescore (`ate compare -rescore`): these estimate ids, of any age, settled or not (invalid stays invalid).
func ScoreSession(transcript string, now float64, only map[string]bool, rescore bool) ([]estimate.Scored, error) {
	now = now0(now)
	maxAge := float64(WindowSeconds)
	if rescore {
		maxAge = 0
	}
	found := EstimatesInSession(transcript, now, maxAge)
	done := Statuses()
	var rows []estimate.Scored
	for i, est := range found {
		if (only != nil && !only[est.ID]) || (!rescore && settled(done[est.ID])) {
			continue // scored once: never redone by the hook
		}
		worker := WorkerOf(est)
		nextTS := inf
		for _, later := range found[i+1:] {
			if WorkerOf(later) == worker {
				nextTS = later.TS
				break
			}
		}
		if !(nextTS == inf) {
			main, _ := SessionStreams(transcript, est.TS)
			replied := false
			for j := range main {
				if main[j].Kind == cclog.KindHuman && main[j].TS < nextTS {
					replied = true
					break
				}
			}
			if !replied {
				continue // superseded: the estimator re-ran for the same worker before anyone replied
			}
		}
		row, err := ScoreWindow(est, transcript, now, nextTS, false)
		if err != nil {
			return rows, err
		}
		if row != nil {
			rows = append(rows, *row)
		}
	}
	return rows, nil
}

// FinalizeQuiet closes open windows whose session went quiet (no next message ever came): final as they ended.
func FinalizeQuiet(now float64) ([]estimate.Scored, error) {
	ests := map[string]estimate.Record{}
	for _, e := range estimate.LoadEstimates() {
		ests[e.ID] = e
	}
	var rows []estimate.Scored
	for _, row := range estimate.LoadScored() {
		est, ok := ests[row.EstimateID]
		if row.Status != "open" || !ok || row.Session == "" || !isFile(row.Session) {
			continue
		}
		info, err := os.Stat(row.Session)
		if err != nil || now-float64(info.ModTime().UnixNano())/1e9 < QuietSeconds {
			continue
		}
		nr, err := ScoreWindow(est, row.Session, now, inf, true)
		if err != nil {
			return rows, err
		}
		if nr != nil {
			rows = append(rows, *nr)
		}
	}
	return rows, nil
}

// LogLine is one line when an estimate is first scored or its status changes; "" for an unchanged re-score.
func LogLine(row estimate.Scored, before string, at time.Time) string {
	status := row.Status
	if status == "" {
		status = "final"
	}
	if status == before {
		return ""
	}
	stamp := at.Format("2006-01-02 15:04:05")
	if status == "unscored" {
		return fmt.Sprintf("%s unscored %s: %s", stamp, row.EstimateID, row.Reason)
	}
	note := ""
	if status != "final" {
		note = " (" + status + ")"
	}
	active := 0.0
	if row.ActiveMin != nil {
		active = *row.ActiveMin
	}
	return fmt.Sprintf("%s scored %s: actual %.1f min vs P50 %.1f%s", stamp, row.EstimateID, active, row.P50, note)
}

var formatRE = regexp.MustCompile(`"format":\s*(\d+)`)

// RatesFormat is the "format" number at the head of rates.json (0 for files written before it existed).
func RatesFormat(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	head := make([]byte, 200)
	n, _ := io.ReadFull(f, head)
	if m := formatRE.FindSubmatch(head[:n]); m != nil {
		v, _ := strconv.Atoi(string(m[1]))
		return v
	}
	return 0
}

// CalibrateLockPath is the lock that keeps many sessions from calibrating at once.
func CalibrateLockPath() string { return filepath.Join(cclog.DataDir, "calibrating.lock") }

// AcquireCalibrateLock takes the calibration lock unless another calibration younger than CalibrateLockSeconds
// holds it. The returned function releases it.
func AcquireCalibrateLock(now float64) (release func(), ok bool) {
	lock := CalibrateLockPath()
	_ = os.MkdirAll(filepath.Dir(lock), 0o755)
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintf(f, "%d", os.Getpid())
			f.Close()
			return func() { _ = os.Remove(lock) }, true
		}
		info, serr := os.Stat(lock)
		if serr != nil { // released between our two calls: try again
			continue
		}
		if now-float64(info.ModTime().UnixNano())/1e9 < CalibrateLockSeconds {
			return nil, false
		}
		_ = os.Remove(lock) // a calibration that died long ago
	}
	return nil, false
}

// SpawnCalibrate starts `ate calibrate -lock` as a detached process that outlives the hook. Tests replace it.
var SpawnCalibrate = func() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "calibrate", "-lock")
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// RecalibrateIfStale measures the rates again (in a detached process) when rates.json is a day old, missing or
// written in an older format. Many sessions stop at once: the lock keeps it to one calibration at a time.
func RecalibrateIfStale(now float64) (bool, error) {
	return recalibrateIfOlder(now, RecalibrateDays*86400)
}

// FallbackRecalibrateSeconds: while a session works with a model that has not been measured, the rates are measured
// again this often, so its own numbers arrive soon after it has enough turns.
const FallbackRecalibrateSeconds = 3600.0

// borrowsRates says whether an estimate of this session had to use another model's speed and that model is still
// not in rates.json.
func borrowsRates(transcript string, now float64) bool {
	var r *rates.Rates
	for _, est := range EstimatesInSession(transcript, now, WindowSeconds) {
		if est.WantedModel == "" {
			continue
		}
		if r == nil {
			data, err := os.ReadFile(filepath.Join(cclog.DataDir, "rates.json"))
			if err != nil || json.Unmarshal(data, &r) != nil || r == nil {
				return false
			}
		}
		if _, _, note, err := model.PickModel(r, est.WantedModel); err == nil && note != "" {
			return true
		}
	}
	return false
}

func recalibrateIfOlder(now, maxAge float64) (bool, error) {
	path := filepath.Join(cclog.DataDir, "rates.json")
	if info, err := os.Stat(path); err == nil && now-float64(info.ModTime().UnixNano())/1e9 < maxAge &&
		RatesFormat(path) >= rates.Format {
		return false, nil
	}
	if info, err := os.Stat(CalibrateLockPath()); err == nil && now-float64(info.ModTime().UnixNano())/1e9 < CalibrateLockSeconds {
		return false, nil
	}
	if err := SpawnCalibrate(); err != nil {
		return false, err
	}
	return true, nil
}

// Hook is the Stop hook: it reads the hook JSON, scores the session's estimates and logs one line per new row or
// status change to autoscore.log. It is silent and never fails the session: every error goes to the log.
func Hook(stdin io.Reader, now float64) {
	now = now0(now)
	logPath := filepath.Join(cclog.DataDir, "autoscore.log")
	logf := func(lines ...string) {
		if len(lines) == 0 {
			return
		}
		_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		for _, l := range lines {
			fmt.Fprintln(f, l)
		}
	}
	stamp := func() string { return time.Now().Format("2006-01-02 15:04:05") }
	defer func() { // a hook must never break the session; keep the error for diagnosis
		if r := recover(); r != nil {
			logf(fmt.Sprintf("%s panic: %v\n%s", stamp(), r, debug.Stack()))
		}
	}()
	data, _ := io.ReadAll(stdin)
	var hook struct {
		TranscriptPath string `json:"transcript_path"`
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &hook); err != nil {
			logf(fmt.Sprintf("%s error: the hook input is not JSON: %v", stamp(), err))
			return
		}
	}
	if hook.TranscriptPath == "" || !isFile(hook.TranscriptPath) {
		return
	}
	before := Statuses()
	rows, err := ScoreSession(hook.TranscriptPath, now, nil, false)
	if err != nil {
		logf(fmt.Sprintf("%s error: %v", stamp(), err))
	}
	quiet, err := FinalizeQuiet(now)
	if err != nil {
		logf(fmt.Sprintf("%s error: %v", stamp(), err))
	}
	var lines []string
	for _, r := range append(rows, quiet...) {
		if l := LogLine(r, before[r.EstimateID], time.Now()); l != "" {
			lines = append(lines, l)
		}
	}
	maxAge := RecalibrateDays * 86400.0
	if borrowsRates(hook.TranscriptPath, now) {
		maxAge = FallbackRecalibrateSeconds
	}
	started, err := recalibrateIfOlder(now, maxAge)
	if err != nil {
		lines = append(lines, fmt.Sprintf("%s error: could not start calibration: %v", stamp(), err))
	} else if started {
		lines = append(lines, stamp()+" recalibrating rates.json in the background")
	}
	logf(lines...)
	if notify.Enabled(cclog.DataDir) && WorkTurnEnded(hook.TranscriptPath, now) {
		PlaySound()
	}
}
