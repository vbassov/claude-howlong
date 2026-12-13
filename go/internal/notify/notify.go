// Package notify plays the short sound that says a turn of estimated work has ended, and keeps the switch that
// turns it off. Play itself is per system (notify_windows.go, notify_darwin.go, notify_other.go); none of them needs
// anything installed beyond what the system has.
package notify

import (
	"os"
	"path/filepath"
	"strings"
)

// offFile exists in the data folder while the sound is off (`ate sound off`).
const offFile = "sound.off"

// Enabled reports whether the sound may play. It is on unless ATE_SOUND is off, 0, false or no, or `ate sound off`
// left its switch file in dataDir.
func Enabled(dataDir string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ATE_SOUND"))) {
	case "off", "0", "false", "no":
		return false
	}
	_, err := os.Stat(filepath.Join(dataDir, offFile))
	return err != nil
}

// SetEnabled turns the sound on or off for good (until the next call).
func SetEnabled(dataDir string, on bool) error {
	path := filepath.Join(dataDir, offFile)
	if on {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte("The sound is off. Run `ate sound on` to turn it on.\n"), 0o644)
}
