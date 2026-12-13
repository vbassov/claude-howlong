package notify

import (
	"syscall"
	"time"
)

// Play sounds the system's "asterisk" notification through user32's MessageBeep. The call returns at once and the
// sound plays on its own, so the short wait keeps a hook process that exits straight after from cutting it off.
func Play() error {
	const iconAsterisk = 0x40
	proc := syscall.NewLazyDLL("user32.dll").NewProc("MessageBeep")
	if r, _, err := proc.Call(iconAsterisk); r == 0 {
		return err
	}
	time.Sleep(1200 * time.Millisecond)
	return nil
}
