//go:build !windows && !darwin

package notify

import (
	"errors"
	"os"
	"os/exec"
)

// playFile tries the sound players a Linux desktop usually has and falls back to the terminal bell when none of
// them works.
func playFile(path string) error {
	for _, c := range [][]string{
		{"paplay", path},
		{"pw-play", path},
		{"aplay", "-q", path},
		{"play", "-q", path},
	} {
		if p, err := exec.LookPath(c[0]); err == nil && exec.Command(p, c[1:]...).Run() == nil {
			return nil
		}
	}
	tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
	if err != nil {
		return errors.New("no sound player found (paplay, pw-play, aplay or play)")
	}
	defer tty.Close()
	_, err = tty.WriteString("\a")
	return err
}
