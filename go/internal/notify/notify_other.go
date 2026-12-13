//go:build !windows && !darwin

package notify

import (
	"os"
	"os/exec"
)

// Play tries the sound players a Linux desktop usually has, with the freedesktop "complete" sound, and falls back
// to the terminal bell when none of them works.
func Play() error {
	for _, c := range [][]string{
		{"paplay", "/usr/share/sounds/freedesktop/stereo/complete.oga"},
		{"canberra-gtk-play", "-i", "complete"},
		{"aplay", "-q", "/usr/share/sounds/alsa/Front_Center.wav"},
	} {
		if path, err := exec.LookPath(c[0]); err == nil && exec.Command(path, c[1:]...).Run() == nil {
			return nil
		}
	}
	tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer tty.Close()
	_, err = tty.WriteString("\a")
	return err
}
