package score

import (
	"os"
	"strconv"
	"testing"
	"time"

	"claude-howlong/internal/rates"
)

// While a session's model is still unmeasured, the Stop hook measures the rates again after an hour, not a day.
func TestAnUnmeasuredModelIsMeasuredAgainSooner(t *testing.T) {
	for _, c := range []struct {
		wanted string
		spawns int
	}{{"claude-sonnet-5-6", 1}, {"", 0}} {
		e := setup(t)
		r := est("E1", e.base+0.5, "t", 1, nil)
		r.WantedModel = c.wanted
		e.writeEstimates(r)
		e.write(e.estimateShown("E1"))
		old := time.Now().Add(-2 * time.Duration(FallbackRecalibrateSeconds) * time.Second)
		// rates with a model that could stand in, two hours old
		if err := os.WriteFile(e.data("rates.json"),
			[]byte(`{"format":`+strconv.Itoa(rates.Format)+`,"models":{"claude-sonnet-5-5":{"turns":100}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(e.data("rates.json"), old, old); err != nil {
			t.Fatal(err)
		}
		runHook(e, `{"transcript_path": `+jsonString(e.session)+`}`)
		if e.spawned != c.spawns {
			t.Errorf("wanted %q: %d calibrations, want %d", c.wanted, e.spawned, c.spawns)
		}
	}
}
