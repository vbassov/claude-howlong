package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/install"
)

// version is set by the release build (-ldflags "-X main.version=1.3.0").
var version = "dev"

// installCmd is `ate install`: copy the program and the agent, register the Stop hook, add the CLAUDE.md rule, and
// measure the rates once.
func installCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	noHook := fs.Bool("no-hook", false, "do not register the automatic-scoring Stop hook")
	noRule := fs.Bool("no-rule", false, "do not add the time-estimate rule to ~/.claude/CLAUDE.md")
	noCalibrate := fs.Bool("no-calibrate", false, "do not measure the rates now")
	if fs.Parse(args) != nil {
		return 2
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := install.Install(self, install.Options{NoHook: *noHook, NoRule: *noRule}, stdout); err != nil {
		fmt.Fprintln(stderr, "ate install:", err)
		return 1
	}
	if !*noCalibrate {
		calibrate(nil)
	}
	return 0
}

// uninstallCmd is `ate uninstall [-purge]`.
func uninstallCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	purge := fs.Bool("purge", false, "also delete your rates, estimate history and the database")
	if fs.Parse(args) != nil {
		return 2
	}
	if err := install.Uninstall(*purge, stdout); err != nil {
		fmt.Fprintln(stderr, "ate uninstall:", err)
		return 1
	}
	return 0
}

// syncCmd is `ate sync`, the plugin's session-start hook: keep the agent text current, and measure the rates once
// if that was never done. It prints nothing.
func syncCmd(stderr io.Writer) int {
	if cclog.Codex {
		if _, err := os.Stat(filepath.Join(cclog.DataDir, "rates.json")); os.IsNotExist(err) {
			calibrate([]string{"-lock"})
		}
		return 0
	}
	needs, err := install.Sync()
	if err != nil {
		fmt.Fprintln(stderr, "ate sync:", err)
		return 1
	}
	if needs {
		calibrate([]string{"-lock"}) // quiet, and skipped while another calibration runs
	}
	return 0
}
