package notify

import "os/exec"

// playFile plays a WAV file with afplay, which every Mac has, and returns when it ends.
func playFile(path string) error {
	return exec.Command("afplay", path).Run()
}
