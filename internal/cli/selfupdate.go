package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/selfupdate"
	"github.com/otinstaller/otinstaller/internal/ui"
)

// devVersion is what a copy built without a version reports (cmd/ot).
const devVersion = "dev"

func (a *app) selfUpdateCmd() *cobra.Command {
	var check bool
	var want string
	cmd := &cobra.Command{
		Use:     "self-update",
		Aliases: []string{"selfupdate"},
		Short:   "Update ot itself to the newest release",
		Long: `Update ot itself to the newest release.

ot downloads the release from otinstaller.com and installs it only if its
checksum list is signed with a release key built into this copy of ot and
the download matches that list. Installed tools are not touched; update
those with ` + "`ot update`" + `.`,
		Example: `  ot self-update
  ot self-update --check
  ot self-update --version 0.3.0`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if want != "" && check {
				return errors.New("use --check or --version, not both")
			}
			return a.selfUpdate(cmd.Context(), selfupdate.New(), want, check, currentExe)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "only say whether a newer release exists")
	cmd.Flags().StringVar(&want, "version", "", "install this release instead of the newest one")
	return cmd
}

// currentExe is the file this copy of ot runs from: the file itself, not a
// link that points to it.
func currentExe() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("finding the ot executable: %w", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return exe, nil
}

// selfUpdate moves this copy of ot to another release. exePath says which
// file that is.
func (a *app) selfUpdate(ctx context.Context, u *selfupdate.Updater, want string, check bool, exePath func() (string, error)) error {
	if a.version == devVersion && want == "" {
		return errors.New("this copy of ot was built from source and has no version to compare with a release.\nBuild it again from newer source, or name a release with --version")
	}
	target := want
	if target == "" {
		latest, err := u.Latest(ctx)
		if err != nil {
			return fmt.Errorf("finding the newest release: %w", err)
		}
		target = latest
		a.rememberLatest(latest)
	}
	switch {
	case target == a.version:
		info("%s ot %s is the newest release", ui.OK(), a.version)
		return nil
	case want == "" && !versionLess(a.version, target):
		// Never step down on its own: an older "latest" is a mistake or an attack.
		info("%s ot %s is newer than the latest release, %s; nothing to do", ui.OK(), a.version, target)
		return nil
	case check:
		info("%s ot %s → %s is available. Run %s to install it.", ui.Yellow("↑"), a.version, ui.Green(target), ui.Bold("ot self-update"))
		return nil
	}

	exe, err := exePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(paths.Cache(), 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(paths.Cache(), "self-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	info("%s Updating ot %s", ui.Cyan("→"), ui.Dim(a.version+" → "+target))
	u.Progress = ui.Progress()
	bin, err := u.Fetch(ctx, target, tmp)
	if errors.Is(err, selfupdate.ErrUnsigned) {
		return fmt.Errorf("release %s is not signed, so ot will not install it by itself.\nInstall it with the script at https://otinstaller.com/install/ instead", target)
	}
	if err != nil {
		return err
	}
	if err := selfupdate.Replace(exe, bin, a.env.OS); err != nil {
		return fmt.Errorf("replacing %s: %w", exe, err)
	}
	info("%s ot is now %s", ui.OK(), ui.Bold(target))
	return nil
}

// rememberLatest records the newest release, so the daily look-up is not
// repeated straight after one made by hand.
func (a *app) rememberLatest(latest string) {
	c := selfupdate.ReadCheck(paths.UpdateCheck())
	c.CheckedAt, c.Latest = time.Now().UTC(), latest
	selfupdate.WriteCheck(paths.UpdateCheck(), c) // best effort
}

// How often ot looks for a newer release of itself and mentions one, and
// how long a command that has finished waits for a look-up still under way.
const (
	updateCheckEvery = 24 * time.Hour
	updateCheckWait  = 400 * time.Millisecond
	updateCheckLimit = 3 * time.Second
)

// noticeCommands are the commands after which a newer release may be
// mentioned: the ones a person runs and reads. Never `ot run` or a tool's
// launcher, whose output belongs to the tool, and never `ot mcp`.
var noticeCommands = map[string]bool{
	"list": true, "search": true, "info": true, "install": true, "update": true,
	"remove": true, "doctor": true, "scan": true, "case": true, "keys": true,
}

// updateCheckWanted reports whether this run may look for a newer release.
// It is one request a day for a text file holding a version number; the
// request carries nothing about this copy of ot or its use.
func (a *app) updateCheckWanted(cmd *cobra.Command) bool {
	if a.version == devVersion || !ui.StderrTTY() {
		return false
	}
	if os.Getenv("OT_NO_UPDATE_CHECK") != "" || os.Getenv("CI") != "" {
		return false
	}
	top := cmd
	for top.Parent() != nil && top.Parent().Parent() != nil {
		top = top.Parent()
	}
	return noticeCommands[top.Name()]
}

// startUpdateCheck looks for a newer release in the background if the last
// look was more than a day ago. The function it returns is called when the
// command has finished: it waits a moment for the look-up and mentions a
// newer release, at most once a day. It never fails the command.
func (a *app) startUpdateCheck(latest func(context.Context) (string, error)) func() {
	path := paths.UpdateCheck()
	c := selfupdate.ReadCheck(path)
	var found chan string
	if time.Since(c.CheckedAt) > updateCheckEvery {
		found = make(chan string, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), updateCheckLimit)
			defer cancel()
			v, err := latest(ctx)
			if err != nil {
				v = ""
			}
			found <- v
		}()
	}
	return func() {
		now := time.Now().UTC()
		changed := false
		if found != nil {
			select {
			case v := <-found:
				// A failed look-up counts too, so that a machine with no
				// network does not try on every command.
				c.CheckedAt = now
				if v != "" {
					c.Latest = v
				}
			case <-time.After(updateCheckWait):
				// Too slow to wait for: try again in an hour, not on the next command.
				c.CheckedAt = now.Add(time.Hour - updateCheckEvery)
			}
			changed = true
		}
		if c.Latest != "" && versionLess(a.version, c.Latest) && now.Sub(c.NotifiedAt) > updateCheckEvery {
			info("\n%s ot %s is available (you have %s). Run %s to update.", ui.Yellow("↑"), ui.Green(c.Latest), a.version, ui.Bold("ot self-update"))
			info("  %s", ui.Dim("OT_NO_UPDATE_CHECK=1 turns this check off."))
			c.NotifiedAt = now
			changed = true
		}
		if changed {
			selfupdate.WriteCheck(path, c) // best effort
		}
	}
}
