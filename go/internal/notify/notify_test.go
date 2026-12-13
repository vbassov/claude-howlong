package notify

import "testing"

func TestTheSoundIsOnUntilItIsSwitchedOff(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ATE_SOUND", "")
	if !Enabled(dir) {
		t.Fatal("the sound should be on by default")
	}
	if err := SetEnabled(dir, false); err != nil || Enabled(dir) {
		t.Fatalf("off: %v, enabled %v", err, Enabled(dir))
	}
	if err := SetEnabled(dir, false); err != nil { // twice is fine
		t.Fatal(err)
	}
	if err := SetEnabled(dir, true); err != nil || !Enabled(dir) {
		t.Fatalf("on: %v, enabled %v", err, Enabled(dir))
	}
	if err := SetEnabled(dir, true); err != nil { // already on is fine
		t.Fatal(err)
	}
}

func TestTheEnvironmentTurnsTheSoundOff(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"off", "OFF", "0", "false", "no", " off "} {
		t.Setenv("ATE_SOUND", v)
		if Enabled(dir) {
			t.Errorf("ATE_SOUND=%q should turn the sound off", v)
		}
	}
	for _, v := range []string{"", "on", "1"} {
		t.Setenv("ATE_SOUND", v)
		if !Enabled(dir) {
			t.Errorf("ATE_SOUND=%q should leave the sound on", v)
		}
	}
}
