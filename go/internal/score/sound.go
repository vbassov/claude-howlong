package score

import (
	"claude-howlong/internal/cclog"
	"claude-howlong/internal/measure"
	"claude-howlong/internal/notify"
)

// MinSoundSeconds: a turn of estimated work shorter than this ends without a sound.
const MinSoundSeconds = 15.0

// PlaySound is what the Stop hook calls; tests replace it so no sound ever plays from a test.
var PlaySound = func() { _ = notify.Play(cclog.DataDir, notify.Choice(cclog.DataDir)) }

// WorkTurnEnded says whether the turn that just ended did work that a howlong estimate was made for: the asking
// session has an estimate whose work has begun (the user gave the go, or the worker already changed something) and
// whose window is still open (no later request began), and the work has run for MinSoundSeconds. The turn that only
// shows the estimate, work of a background agent or of several sessions, and turns after a new request do not count.
func WorkTurnEnded(transcript string, now float64) bool {
	for _, est := range EstimatesInSession(transcript, now, WindowSeconds) {
		if WorkerOf(est) != "session" {
			continue
		}
		main, _ := SessionStreams(transcript, est.TS)
		if !measure.WorkBegun(main, est.TS, inf) {
			continue
		}
		start := measure.WorkStart(main, est.TS, inf)
		if TaskEnd(main, start) != inf { // a later request began: this turn is not the estimated work
			continue
		}
		last := start
		for i := range main {
			if t := eventTime(&main[i]); t > last {
				last = t
			}
		}
		if last-start >= MinSoundSeconds {
			return true
		}
	}
	return false
}
