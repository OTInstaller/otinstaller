package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/proxy"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/ui"
)

// proxyEnv names a proxy for every run, as --proxy does for one.
const proxyEnv = "OT_PROXY"

// proxyHelp is the part of a command's help that explains --proxy.
const proxyHelp = `With --proxy or --tor, ot starts a tool only if it has been checked to send
its traffic through a proxy, and stops if the proxy does not answer. A tool
that would connect directly is not started. OT_PROXY sets a proxy for every
run ("tor" for --tor); --proxy= turns it off for one.`

// proxyFlags adds --proxy and --tor to a command that starts tools.
func proxyFlags(cmd *cobra.Command) {
	cmd.Flags().String("proxy", "", "send the tools' traffic through this proxy, such as socks5h://127.0.0.1:9050")
	cmd.Flags().Bool("tor", false, "send the tools' traffic through the Tor running on this machine")
}

// useProxy reads --proxy, --tor and OT_PROXY, and checks that the proxy
// answers. Until it has run, nothing goes through a proxy.
func (a *app) useProxy(cmd *cobra.Command) error {
	raw, _ := cmd.Flags().GetString("proxy")
	tor, _ := cmd.Flags().GetBool("tor")
	named := cmd.Flags().Changed("proxy")
	switch {
	case tor && named && raw != "":
		return errors.New("--proxy and --tor both name a proxy: use one")
	case tor:
	case named:
		// An empty --proxy asks for a direct run, whatever OT_PROXY says.
	default:
		raw = strings.TrimSpace(os.Getenv(proxyEnv))
		tor = strings.EqualFold(raw, "tor")
	}
	var err error
	switch {
	case tor:
		a.proxy, err = proxy.Tor(cmd.Context())
		return err
	case raw == "":
		a.proxy = nil
		return nil
	}
	if a.proxy, err = proxy.Parse(raw); err != nil {
		return err
	}
	return a.proxy.Check(cmd.Context())
}

// proxyAsked reports whether this run was asked to use a proxy, by a flag
// or by OT_PROXY, before the proxy itself has been looked at. A run that
// was reports nothing about itself: someone hiding where their requests
// come from has not asked ot to make one of its own.
func proxyAsked(cmd *cobra.Command) bool {
	if os.Getenv(proxyEnv) != "" {
		return true
	}
	for _, name := range []string{"proxy", "tor"} {
		if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
			return true
		}
	}
	return false
}

// proxyBlock says why a tool cannot run through the proxy in use, or "" if
// it can, or if there is no proxy.
func (a *app) proxyBlock(tool string) string {
	if a.proxy == nil {
		return ""
	}
	if inst := a.st.Get(tool); inst != nil && inst.Method == registry.Docker {
		return "it is installed with Docker, and ot does not set a proxy up inside a container"
	}
	return a.proxy.Why(tool)
}

// proxyRefusal is the error for a tool that was asked for by name and
// cannot run through the proxy.
func (a *app) proxyRefusal(tool, why string) error {
	return fmt.Errorf("%s was not started, because it would not go through the proxy at %s: %s.\n"+
		"To run it with a direct connection, leave the proxy out (--proxy= does that while %s is set)", tool, a.proxy, why, proxyEnv)
}

// proxyNotice says once, before tools start, that a proxy is in use, and
// which of the tools about to run look names up without it.
func (a *app) proxyNotice(tools ...string) {
	if a.proxy == nil {
		return
	}
	info("%s Through the proxy at %s", ui.Cyan("→"), ui.Bold(a.proxy.String()))
	var local []string
	for _, tool := range tools {
		if r, ok := proxy.RuleFor(tool); ok && r.LocalDNS && !hasFold(local, tool) {
			local = append(local, tool)
		}
	}
	if len(local) > 0 {
		info("  %s", ui.Dim(fmt.Sprintf("%s %s names up through this machine's own resolver before connecting through the proxy.",
			strings.Join(local, ", "), plural(len(local), "looks", "look"))))
	}
}
