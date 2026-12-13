package main

import (
	"fmt"
	"io"
	"strings"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/notify"
)

const soundUsage = "usage: ate sound [on | off | status | list | use NAME | test [NAME]]"

// soundCmd is `ate sound`: the sound that plays when a turn of estimated work ends.
func soundCmd(args []string, stdout, stderr io.Writer) int {
	action := "status"
	if len(args) > 0 {
		action = args[0]
	}
	dir := cclog.DataDir
	fail := func(err error) int { fmt.Fprintln(stderr, "ate sound:", err); return 1 }
	switch action {
	case "on", "off":
		if err := notify.SetEnabled(dir, action == "on"); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "The sound is", action+".")
	case "list":
		cur := notify.Choice(dir)
		for _, n := range notify.Names() {
			mark := "  "
			if n == cur {
				mark = "* "
			}
			fmt.Fprintln(stdout, mark+n)
		}
	case "use":
		if len(args) != 2 {
			fmt.Fprintln(stderr, soundUsage)
			return 2
		}
		if err := notify.SetChoice(dir, args[1]); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "Chosen:", args[1])
		if err := notify.Play(dir, args[1]); err != nil {
			return fail(err)
		}
	case "test":
		name := notify.Choice(dir)
		if len(args) > 1 {
			name = args[1]
		}
		if err := notify.Play(dir, name); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "Played:", name)
	case "status":
		state := "on"
		if !notify.Enabled(dir) {
			state = "off (ATE_SOUND or `ate sound off`)"
		}
		fmt.Fprintf(stdout, "The sound is %s. Sound: %s (of %s). It plays when a turn of work you asked an estimate for ends.\n",
			state, notify.Choice(dir), strings.Join(notify.Names(), ", "))
	default:
		fmt.Fprintln(stderr, soundUsage)
		return 2
	}
	return 0
}
