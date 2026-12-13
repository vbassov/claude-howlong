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

func TestTheBundledSoundsAreValidWavFiles(t *testing.T) {
	names := Names()
	if len(names) < 3 || !known(Default) {
		t.Fatalf("sounds %v, default %q", names, Default)
	}
	for _, n := range names {
		b, err := bundled.ReadFile("sounds/" + n + ".wav")
		if err != nil || len(b) < 1000 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
			t.Errorf("%s: not a WAV file (%d bytes, %v)", n, len(b), err)
		}
	}
}

func TestTheChoiceIsKeptAndAnUnknownNameIsRefused(t *testing.T) {
	dir := t.TempDir()
	if got := Choice(dir); got != Default {
		t.Fatalf("default %q", got)
	}
	if err := SetChoice(dir, "no-such-sound"); err == nil {
		t.Error("an unknown sound was accepted")
	}
	if err := SetChoice(dir, "glass"); err != nil || Choice(dir) != "glass" {
		t.Errorf("%v, %q", err, Choice(dir))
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
