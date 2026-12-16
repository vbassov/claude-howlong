// Command ate estimates how long a Claude Code worker will take on a task, in AI wall-clock time: estimate (P10/P50/P90 minutes from operation
// counts), calibrate (rates from your transcripts), compare (score an estimate against what happened), autoscore
// (the Stop hook that does it after every turn), history (past requests with real minutes), backtest, and
// timesplit, a diagnostic that says where the time of past requests went (model turns, tools, other).
package main

import (
	"claude-howlong/internal/cclog"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	if cclog.Codex && (os.Args[1] == "install" || os.Args[1] == "uninstall") {
		fmt.Fprintln(os.Stderr, "Use the Codex plugin manager to install or remove How Long.")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "calibrate":
		calibrate(os.Args[2:])
	case "timesplit":
		timesplit(os.Args[2:])
	case "backtest":
		backtestCmd(os.Args[2:])
	case "estimate":
		os.Exit(estimateCmd(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	case "compare":
		os.Exit(compareCmd(os.Args[2:], os.Stdout, os.Stderr))
	case "autoscore":
		os.Exit(autoscoreCmd(os.Stdin))
	case "history":
		os.Exit(historyCmd(os.Args[2:], os.Stdout, os.Stderr))
	case "install":
		os.Exit(installCmd(os.Args[2:], os.Stdout, os.Stderr))
	case "uninstall":
		os.Exit(uninstallCmd(os.Args[2:], os.Stdout, os.Stderr))
	case "sync":
		os.Exit(syncCmd(os.Stderr))
	case "sound":
		os.Exit(soundCmd(os.Args[2:], os.Stdout, os.Stderr))
	case "version":
		fmt.Println(version)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: ate estimate COUNTS.json|-   (also: -record-job NAME SECONDS, -jobs)\n"+
		"       ate compare [-id E...] [-session F] [-until TIME] | -report | -invalidate ID... | -rescore [ID...]\n"+
		"       ate history [-project P] [-everywhere] [-limit N] [-days N] [WORD...]\n"+
		"       ate autoscore   (Stop hook: reads the hook JSON on stdin)\n"+
		"       ate sound [on|off|status|list|use NAME|test [NAME]]   (the sound at the end of estimated work)\n"+
		"       ate calibrate [-days 60] [-out FILE] [-nocache]\n"+
		"       ate install [-no-hook] [-no-rule] [-no-calibrate] | uninstall [-purge] | sync (plugin session start) | version\n"+
		"       ate backtest [-folds N -share S] [-bakeoff]\n"+
		"       ate timesplit [-days 60] [-rows OUT.jsonl]")
	os.Exit(2)
}
