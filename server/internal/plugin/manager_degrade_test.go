package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeNodeInPath 在临时目录放一个可执行的 node 并只把该目录放进 PATH，
// 让 resolveNode 走「系统 node 可用」分支（覆盖「有 node 但缺运行层」的路径）。
func fakeNodeInPath(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake node script requires a POSIX shell")
	}
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "node"), []byte("#!/bin/sh\necho v22.0.0\n"), 0o755))
	t.Setenv("PATH", dir)
}

// 回归：裸机单二进制没有 /app/plugins/bin/gospeak.runtime 时，
// Start 必须降级（禁用插件）而不是 panic 或返回错误。
func TestManagerStartDegradesWhenRuntimeBinaryMissing(t *testing.T) {
	fakeNodeInPath(t)
	m := NewManager(t.TempDir(), nil)

	require.NotPanics(t, func() {
		require.NoError(t, m.Start(context.Background()))
	})

	status := m.RuntimeStatus()
	require.False(t, status.Ready)
	require.Contains(t, status.Reason, "runtime binary not found")
	require.NotEmpty(t, status.Hint)
	require.False(t, m.Started())
	require.True(t, m.noRuntime)
}

// 回归：运行层握手失败（二进制存在但起不来）同样降级，且错误摘要不含子进程输出/凭据。
func TestManagerStartDegradesWhenHandshakeFails(t *testing.T) {
	fakeNodeInPath(t)
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "bin"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "bin", "gospeak.runtime"), []byte("#!/bin/sh\n"), 0o755))

	m := NewManager(root, nil)
	m.shutdownTimeout = 10 * time.Millisecond
	m.deps.runtimeStart = func(context.Context, string, string) (string, func() error, error) {
		return "", nil, errors.New("spawn failed\nGOSPEAK_PLUGIN_CREDENTIAL=super-secret-token")
	}

	require.NotPanics(t, func() {
		require.NoError(t, m.Start(context.Background()))
	})

	status := m.RuntimeStatus()
	require.False(t, status.Ready)
	require.Contains(t, status.Reason, "handshake failed")
	require.Contains(t, status.Reason, "spawn failed")
	// 多行错误被压成单行，凭据（第二行）不会进入日志/管理接口可见的状态。
	require.NotContains(t, status.Reason, "\n")
	require.NotContains(t, status.Reason, "super-secret-token")
	require.True(t, m.noRuntime)
	require.False(t, m.Started())
}

// 运行层未就绪时，运行时管理接口必须给出可操作错误而不是裸 "runtime not started"。
func TestRuntimeCallsReportActionableErrorWhenNotReady(t *testing.T) {
	m := NewManager(t.TempDir(), nil)

	_, _, err := m.RuntimeInstall(context.Background(), "node", "v22.0.0", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Node.js 22+")

	_, err = m.RuntimeList(context.Background(), "node")
	require.Error(t, err)
	require.Contains(t, err.Error(), "/app/plugins/bin/gospeak.runtime")

	_, _, err = m.RuntimeUse(context.Background(), "node", "v22.0.0")
	require.Error(t, err)
	require.Contains(t, err.Error(), "restart the service")
}

func TestSanitizeRuntimeErrorKeepsSingleLineAndBounded(t *testing.T) {
	require.Equal(t, "", sanitizeRuntimeError(nil))
	require.Equal(t, "boom", sanitizeRuntimeError(errors.New("boom\nsecret")))

	long := strings.Repeat("x", 400)
	got := sanitizeRuntimeError(errors.New(long))
	require.LessOrEqual(t, len([]rune(got)), 161)
	require.True(t, strings.HasSuffix(got, "…"))
}
