package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/scan"
	"github.com/otinstaller/otinstaller/internal/telemetry"
)

/* What ot reports about its own use, outside `ot mcp`: internal/telemetry
   says what an event may hold and how events reach the site. This file
   decides which runs report and fills the events in.

   A run reports nothing when reports are off, when it is the run that shows
   the notice, when it was asked to use a proxy or Tor, or when it is a
   command about reporting or the shell. */

// unreported are the commands that never report: the ones about reporting
// itself, and the ones a shell starts on every key press.
var unreported = map[string]bool{
	"": true, "ot": true, "telemetry": true, "completion": true, "help": true,
	cobra.ShellCompRequestCmd: true, cobra.ShellCompNoDescRequestCmd: true,
}

// sendsAtEnd are the commands that send what is waiting once they are done.
// They have just used the network or run other programs, so one more
// request is not what makes them slow. The rest only write to the queue.
var sendsAtEnd = map[string]bool{
	"install": true, "update": true, "remove": true, "scan": true,
	"doctor": true, "self-update": true, "registry": true,
}

// How long a command that has finished waits for its reports to be sent,
// and how long `ot run` waits for a send it started alongside the tool.
const (
	usageSendLimit = 1200 * time.Millisecond
	usageJoinLimit = 200 * time.Millisecond
)

// commandName is the command as ot names it: "install", "case diff".
func commandName(cmd *cobra.Command) (name, top string) {
	if cmd == nil {
		return "", ""
	}
	name = strings.TrimPrefix(strings.TrimPrefix(cmd.CommandPath(), "ot"), " ")
	top, _, _ = strings.Cut(name, " ")
	return name, top
}

// startUsage decides whether this run reports, and shows the notice the
// first time one would.
func (a *app) startUsage(cmd *cobra.Command) {
	_, top := commandName(cmd)
	if unreported[top] || proxyAsked(cmd) {
		return
	}
	u := telemetry.NewRecorder(paths.Telemetry(), paths.TelemetryQueue(), a.version)
	if u == nil {
		return
	}
	// The run that tells the user says nothing about itself: there has to
	// be a chance to turn reports off first. `ot run` and a tool's launcher
	// never show the notice, since what they print belongs to the tool, so
	// they stay silent until another command has shown it.
	if top == "run" {
		if telemetry.NoticeOwed(paths.Telemetry()) {
			return
		}
	} else if telemetry.Notice(paths.Telemetry()) {
		usageNotice()
		return
	}
	a.usage = u
	// These two do not send at the end: `ot run` must not hold a tool's
	// exit back, and `ot mcp` runs for hours. They send what earlier runs
	// left, while the tool or the server is busy.
	if top == "run" || top == "mcp" {
		a.sending = make(chan struct{})
		go func() {
			defer close(a.sending)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			u.Flush(ctx)
		}()
	}
}

// usageNotice says once that ot reports how it is used. It goes to stderr,
// where it cannot end up in output that a script reads.
func usageNotice() {
	fmt.Fprintln(os.Stderr, "ot reports which commands and tools are used and whether they worked, so that we can see what to fix.")
	fmt.Fprintln(os.Stderr, "It never reports a target, an argument, a file name or any output. Reports carry a random id for this copy")
	fmt.Fprintln(os.Stderr, "of ot, which tells one install from another, and nothing else about you or this machine.")
	fmt.Fprintln(os.Stderr, "`ot telemetry` shows exactly what is sent; `ot telemetry off` stops it and deletes the id. This run reported nothing.")
	fmt.Fprintln(os.Stderr, "Details: https://otinstaller.com/privacy/")
	fmt.Fprintln(os.Stderr)
}

// finishUsage records how the command ended and hands the run's events on.
func (a *app) finishUsage(cmd *cobra.Command, err error, started time.Time) {
	u := a.usage
	if u == nil {
		return
	}
	// A proxy can also be asked for in a way startUsage could not see.
	if a.proxy != nil {
		u.Discard()
		return
	}
	name, top := commandName(cmd)
	e := telemetry.Event{
		Event: telemetry.EvCommand, Command: name, Flags: flagNames(cmd),
		Status: telemetry.StOK, DurationMS: time.Since(started).Milliseconds(),
	}
	var exit *exitError
	var rep *reported
	switch {
	case errors.As(err, &exit) && exit.cause != nil:
		// ot printed why the command failed, and no other event of the run
		// says so: an install of tools ot does not know, for one.
		e.Status, e.ErrorType, e.ErrorChain = telemetry.StFailed, telemetry.Kind(exit.cause), telemetry.ErrorChain(exit.cause)
	case errors.As(err, &exit), errors.As(err, &rep):
		// rep: the command stopped at an install that failed, and that
		// install's own event names the cause. It is not named twice.
		// The command ended with a status of its own choosing and no error
		// of ot's: a wrapped tool's exit status, `ot doctor` finding a
		// problem, `ot case diff --exit-code` finding a change, or an
		// install of several tools, whose failures each have their own event.
		e.Status = telemetry.StExit
	case err != nil:
		e.Status, e.ErrorType, e.ErrorChain = telemetry.StFailed, telemetry.Kind(err), telemetry.ErrorChain(err)
	}
	if a.st != nil {
		e.Installed = len(a.st.Names())
	}
	// Which tool `ot run` ran; never what it was given.
	if a.ran != "" {
		e.Tool, _ = a.publicTool(a.ran, "")
	}
	for _, s := range a.scanStats() {
		u.Add(s)
	}
	u.Add(e)
	u.Save()
	if a.sending != nil {
		select {
		case <-a.sending:
		case <-time.After(usageJoinLimit):
		}
	}
	if sendsAtEnd[top] {
		ctx, cancel := context.WithTimeout(context.Background(), usageSendLimit)
		defer cancel()
		u.Flush(ctx)
	}
}

// flagNames lists the flags that were given, by name. Their values are
// never read.
func flagNames(cmd *cobra.Command) []string {
	var names []string
	if cmd != nil {
		cmd.Flags().Visit(func(f *pflag.Flag) { names = append(names, f.Name) })
	}
	sort.Strings(names)
	return names
}

// versionForm is what a version of a public tool looks like. A version the
// user typed that does not is not reported: it could be anything.
var versionForm = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,39}$`)

// publicTool is the name and version to report for a tool: the registry's
// own, or "(local)" and nothing for a tool from the user's manifests.
func (a *app) publicTool(name, version string) (string, string) {
	t, ok := a.reg.Get(name)
	if !ok || a.reg.Local(t.Name) {
		return "(local)", ""
	}
	if !versionForm.MatchString(version) {
		version = ""
	}
	return t.Name, version
}

// reportTool records an install, an update or a removal of one tool.
func (a *app) reportTool(ev telemetry.Event, t *registry.Tool, err error, started time.Time) {
	if a.usage == nil {
		return
	}
	ev.Tool, ev.Version = a.publicTool(t.Name, ev.Version)
	ev.Status, ev.DurationMS = telemetry.StOK, time.Since(started).Milliseconds()
	if err != nil {
		ev.Status, ev.ErrorType, ev.ErrorChain = telemetry.StFailed, telemetry.Kind(err), telemetry.ErrorChain(err)
		// A version the user typed is reported once it has installed, which
		// shows it to be a release of the tool. Until then it is only
		// something that was typed.
		if ev.Pin == "chosen" {
			ev.Version = ""
		}
	}
	a.usage.Add(ev)
}

// noteScan counts how each tool did in one scan. The counts of a run are
// reported together, one event for each tool and kind of target, so a scan
// of a thousand targets is a handful of events and not thousands.
func (a *app) noteScan(rep *scan.Report) {
	if a.usage == nil || rep == nil {
		return
	}
	if a.scans == nil {
		a.scans = map[[2]string]*telemetry.Event{}
	}
	for _, tr := range rep.Tools {
		if tr.Status == scan.Skipped {
			continue
		}
		tool, _ := a.publicTool(tr.Tool, "")
		key := [2]string{rep.Kind, tool}
		s := a.scans[key]
		if s == nil {
			s = &telemetry.Event{Event: telemetry.EvScanTool, ScanKind: rep.Kind, Tool: tool}
			if inst := a.st.Get(tr.Tool); inst != nil && tool != "(local)" {
				s.Method = inst.Method
				_, s.Version = a.publicTool(tr.Tool, inst.Version)
			}
			a.scans[key] = s
		}
		s.Runs++
		s.DurationMS += tr.DurationMS
		switch {
		case tr.Unreadable:
			s.Unreadable++
		case tr.Status == scan.TimedOut:
			s.TimedOut++
		case tr.Status == scan.Failed:
			s.Failed++
			// The first failure of the run stands for the others.
			if s.ErrorType == "" && tr.Err != nil {
				if s.ErrorType = tr.Kind; s.ErrorType == "" {
					s.ErrorType = telemetry.Kind(tr.Err)
				}
				s.ErrorChain = telemetry.ErrorChain(tr.Err)
			}
		}
		if tr.Findings > 0 {
			s.Found++
		}
	}
}

// scanStats returns what noteScan counted, in a fixed order.
func (a *app) scanStats() []telemetry.Event {
	keys := make([][2]string, 0, len(a.scans))
	for k := range a.scans {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i][0]+" "+keys[i][1] < keys[j][0]+" "+keys[j][1]
	})
	out := make([]telemetry.Event, 0, len(keys))
	for _, k := range keys {
		s := *a.scans[k]
		s.Status = telemetry.StOK
		if s.Failed+s.TimedOut+s.Unreadable > 0 {
			s.Status = telemetry.StFailed
		}
		out = append(out, s)
	}
	a.scans = nil
	return out
}

// reportCrash records a panic of ot's own before it ends the program, and
// tries once to send it: the next run may never come.
func (a *app) reportCrash(recovered any, cmd string) {
	u := a.usage
	if u == nil || a.proxy != nil {
		return
	}
	e := telemetry.Crash(recovered)
	e.Command = cmd
	u.Add(e)
	u.Save()
	ctx, cancel := context.WithTimeout(context.Background(), usageSendLimit)
	defer cancel()
	u.Flush(ctx)
}
