package plugin

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// 没有 Node 运行时的时候，Start 必须降级：主服务可启动、插件能力禁用。
func TestManagerStartWithoutNodeDoesNotPanic(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	m := NewManager(t.TempDir(), nil)
	require.NotPanics(t, func() {
		require.NoError(t, m.Start(context.Background()))
	})
	require.True(t, m.noRuntime)

	status := m.RuntimeStatus()
	require.False(t, status.Ready)
	require.Contains(t, status.Reason, "node runtime not found")
	require.NotEmpty(t, status.Hint)
}
