package notify

import (
	"syscall"
	"unsafe"
)

// playFile plays a WAV file through winmm's PlaySound and returns when it ends. If that fails it falls back to the
// system's "asterisk" beep.
func playFile(path string) error {
	const (
		sndNoDefault = 0x0002
		sndFilename  = 0x00020000
	)
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	r, _, callErr := syscall.NewLazyDLL("winmm.dll").NewProc("PlaySoundW").Call(uintptr(unsafe.Pointer(p)), 0, sndNoDefault|sndFilename)
	if r != 0 {
		return nil
	}
	if r, _, _ := syscall.NewLazyDLL("user32.dll").NewProc("MessageBeep").Call(0x40); r != 0 {
		return nil
	}
	return callErr
}
