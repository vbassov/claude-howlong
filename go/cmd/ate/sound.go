package main

import (
	"fmt"
	"io"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/notify"
)

// soundCmd is `ate sound [on|off|test|status]`: the sound that plays when a turn of estimated work ends.
func soundCmd(args []string, stdout, stderr io.Writer) int {
	action := "status"
	if len(args) > 0 {
		action = args[0]
	}
	switch action {
	case "on", "off":
		if err := notify.SetEnabled(cclog.DataDir, action == "on"); err != nil {
			fmt.Fprintln(stderr, "ate sound:", err)
			return 1
		}
		fmt.Fprintln(stdout, "The sound is", action+".")
	case "test":
		if err := notify.Play(); err != nil {
			fmt.Fprintln(stderr, "ate sound: could not play a sound:", err)
			return 1
		}
		fmt.Fprintln(stdout, "Played the sound.")
	case "status":
		state := "on"
		if !notify.Enabled(cclog.DataDir) {
			state = "off (ATE_SOUND or `ate sound off`)"
		}
		fmt.Fprintln(stdout, "The sound is", state+". It plays when a turn of work you asked an estimate for ends.")
	default:
		fmt.Fprintln(stderr, "usage: ate sound [on|off|test|status]")
		return 2
	}
	return 0
}
