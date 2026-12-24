package plugin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLaunchExecutesRelativeCommandInPluginDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture uses POSIX sh")
	}
	m, _, _ := makeManager(t, nil, nil)
	m.runtimes["sh"] = "/bin/sh"
	m.deps.command = func(name string, args ...string) managerCmd {
		return &execCmd{cmd: exec.Command(name, args...)}
	}
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "bin"), 0o755))
	out := filepath.Join(t.TempDir(), "env.txt")
	script := "#!/bin/sh\n{ pwd; echo \"$GOSPEAK_PLUGIN_CREDENTIAL\"; echo \"$GOSPEAK_PLUGIN_STATE_DIR\"; } > \"$1\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bin", "run.sh"), []byte(script), 0o755))
	md := PluginMetadata{
		PluginID: "com.example.relative", Name: "fake", Version: "1.0.0",
		Runtime: "sh",
		Command: []string{"sh", "./bin/run.sh", out},
	}
	require.NoError(t, m.launch(context.Background(), md, dir, ""))
	deadline := time.Now().Add(2 * time.Second)
	var data []byte
	for time.Now().Before(deadline) {
		if d, err := os.ReadFile(out); err == nil && strings.Count(string(d), "\n") >= 3 {
			data = d
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.NotEmpty(t, data, "plugin command did not run")
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	wantDir, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	require.Equal(t, wantDir, lines[0])
	require.NotEmpty(t, lines[1], "GOSPEAK_PLUGIN_CREDENTIAL not injected")
	require.NotEmpty(t, lines[2], "GOSPEAK_PLUGIN_STATE_DIR not injected")
}
