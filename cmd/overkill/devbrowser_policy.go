package main

import (
	"os"
	"strconv"

	"github.com/Sahaj-Tech-ltd/overkill/internal/browser/devbrowser"
)

// newDevBrowserManager builds the dev-browser manager for agent tools. The
// default manager fails closed (restricted-network browsing is not
// implemented), so devbrowser_open/browser_snapshot/devbrowser_click/
// browser_type refuse every call. An operator who trusts the network the
// browser can reach (for example local development) opts in by starting
// overkill with OVERKILL_DEV_BROWSER_TRUSTED_NETWORK=1. The agent cannot
// change this: it is read from the process environment at startup.
func newDevBrowserManager() *devbrowser.Manager {
	return devbrowser.NewManagerWithOptions(devbrowser.Options{TrustedNetwork: devBrowserTrustedNetwork(os.Getenv(devbrowser.TrustedNetworkEnv))})
}

func devBrowserTrustedNetwork(raw string) bool {
	on, err := strconv.ParseBool(raw)
	return err == nil && on
}
