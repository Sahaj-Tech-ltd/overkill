package agent

import (
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/stretchr/testify/require"
)

func TestSwitchModelRefusesWhileRunningAndSwapsProvider(t *testing.T) {
	first := providers.NewMockProvider("first", nil, nil)
	second := providers.NewMockProvider("second", nil, nil)
	a := &Agent{provider: first, model: "a"}

	a.running.Store(true)
	require.ErrorIs(t, a.SwitchModel(second, nil, "b"), ErrTurnRunning)
	require.Equal(t, "a", a.Model())
	a.running.Store(false)

	require.Error(t, a.SwitchModel(nil, nil, "  "))
	require.NoError(t, a.SwitchModel(nil, nil, "b"))
	require.Equal(t, "b", a.Model())
	require.Same(t, first, a.currentProvider(), "nil provider keeps the current one")

	limits := providers.TokenLimitsFor(nil, 0)
	require.NoError(t, a.SwitchModel(second, limits, "c"))
	require.Equal(t, "c", a.Model())
	require.Same(t, second, a.currentProvider())
	require.NotNil(t, a.tokenLimits)
	require.False(t, a.running.Load(), "the run flag is released after the swap")
}
