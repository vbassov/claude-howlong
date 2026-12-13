package notify

import "os/exec"

// Play sounds the system's "Glass" alert with afplay, which every Mac has.
func Play() error {
	return exec.Command("afplay", "/System/Library/Sounds/Glass.aiff").Run()
}
