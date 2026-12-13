// Package notify plays the short sound that says a turn of estimated work has ended, and keeps the user's choices:
// on or off, and which of the bundled sounds. The sounds are WAV files built into the program; they are written to
// the data folder once and played from there by what the system has (notify_windows.go, notify_darwin.go,
// notify_other.go), so nothing needs installing.
package notify

import (
	"bytes"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

//go:embed sounds/*.wav
var bundled embed.FS

// Default is the sound used until the user picks another.
const Default = "chime"

const (
	offFile    = "sound.off"    // exists in the data folder while the sound is off (`ate sound off`)
	choiceFile = "sound.choice" // holds the name of the chosen sound
)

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

// Names lists the bundled sounds.
func Names() []string {
	entries, _ := bundled.ReadDir("sounds")
	var names []string
	for _, e := range entries {
		names = append(names, strings.TrimSuffix(e.Name(), ".wav"))
	}
	sort.Strings(names)
	return names
}

func known(name string) bool {
	return slices.Contains(Names(), name)
}

// Choice is the sound the user picked (the default when none, or when the pick no longer exists).
func Choice(dataDir string) string {
	b, err := os.ReadFile(filepath.Join(dataDir, choiceFile))
	if name := strings.TrimSpace(string(b)); err == nil && known(name) {
		return name
	}
	return Default
}

// SetChoice makes name the sound that plays.
func SetChoice(dataDir, name string) error {
	if !known(name) {
		return fmt.Errorf("no sound called %q (choose one of: %s)", name, strings.Join(Names(), ", "))
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dataDir, choiceFile), []byte(name+"\n"), 0o644)
}

// Play plays the bundled sound called name and returns when it has finished.
func Play(dataDir, name string) error {
	data, err := bundled.ReadFile("sounds/" + name + ".wav")
	if err != nil {
		return fmt.Errorf("no sound called %q (choose one of: %s)", name, strings.Join(Names(), ", "))
	}
	dir := filepath.Join(dataDir, "sounds")
	path := filepath.Join(dir, name+".wav")
	if cur, err := os.ReadFile(path); err != nil || !bytes.Equal(cur, data) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return err
		}
	}
	return playFile(path)
}
