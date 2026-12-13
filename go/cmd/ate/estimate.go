package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"claude-howlong/internal/estimate"
)

// estimateCmd answers a counts JSON (a file, or - for stdin) with P10/P50/P90 minutes, and keeps the named long jobs.
func estimateCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("estimate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	record := fs.String("record-job", "", "store one measured run of a named long job: -record-job NAME SECONDS; a declared command "+
		"with that name (or \"job\": NAME) then uses these times instead of fallback_seconds")
	list := fs.Bool("jobs", false, "list the recorded jobs")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(msg string) int { fmt.Fprintln(stderr, "ate estimate: "+msg); return 2 }

	switch {
	case *record != "":
		if fs.NArg() != 1 {
			return fail("-record-job takes a name and a number of seconds")
		}
		secs, err := strconv.ParseFloat(fs.Arg(0), 64)
		if err != nil {
			return fail("seconds must be a number: " + fs.Arg(0))
		}
		job, err := estimate.RecordJob(*record, secs)
		if err != nil {
			return fail(err.Error())
		}
		fmt.Fprintf(stdout, "Recorded job '%s': %.0f s\n", job.Name, job.Seconds)
		return 0
	case *list:
		fmt.Fprintln(stdout, strings.Join(estimate.JobLines(estimate.LoadJobs()), "\n"))
		return 0
	case fs.NArg() != 1:
		return fail("give a counts JSON file (or - for stdin), -record-job or -jobs")
	}

	var data []byte
	var err error
	if fs.Arg(0) == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(fs.Arg(0))
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	res, err := estimate.Run(data, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	estimate.Fprint(stdout, res)
	return 0
}
