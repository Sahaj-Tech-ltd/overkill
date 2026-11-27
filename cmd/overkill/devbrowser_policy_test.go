package main

import (
	"errors"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/browser/devbrowser"
	"github.com/stretchr/testify/require"
)

func TestDevBrowserTrustedNetworkOptIn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "0": false, "no": false, "1": true, "true": true, "TRUE": true} {
		require.Equal(t, want, devBrowserTrustedNetwork(raw), raw)
	}
}

func TestDevBrowserDefaultFailsClosedWithHint(t *testing.T) {
	t.Setenv(devbrowser.TrustedNetworkEnv, "")
	m := newDevBrowserManager()
	defer m.Shutdown()
	_, err := m.Open("p", "http://127.0.0.1:1")
	require.True(t, errors.Is(err, devbrowser.ErrNetworkIsolationUnavailable), "%v", err)
	require.ErrorContains(t, err, devbrowser.TrustedNetworkEnv)
}
