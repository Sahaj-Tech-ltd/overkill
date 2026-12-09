package main

import (
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/audit"
	"github.com/stretchr/testify/require"
)

func TestParseAuditClaims(t *testing.T) {
	claims, err := parseAuditClaims(`[{"description":"added x","files":["a.go"],"tests_pass":true}]`, "")
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.True(t, claims[0].TestsPass)
	_, err = parseAuditClaims("", "")
	require.ErrorContains(t, err, "claims required")
	_, err = parseAuditClaims(`[]`, "")
	require.Error(t, err)
	_, err = parseAuditClaims(`[{"files":["a"]}]`, "")
	require.ErrorContains(t, err, "description")
}

func TestAuditBaselineRoundTripPerWorkspace(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	ws1, ws2 := t.TempDir(), t.TempDir()
	snap := &audit.Snapshot{Time: time.Now().UTC(), GitSHA: "abc", Files: map[string]string{"a.go": "h"}}
	require.NoError(t, saveAuditBaseline(ws1, snap))
	got, err := loadAuditBaseline(ws1)
	require.NoError(t, err)
	require.Equal(t, "abc", got.GitSHA)
	require.Equal(t, "h", got.Files["a.go"])
	_, err = loadAuditBaseline(ws2)
	require.ErrorContains(t, err, "overkill audit start")
}
