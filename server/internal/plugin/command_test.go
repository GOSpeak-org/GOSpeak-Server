package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"GOSpeak/internal/plugin/gen"
)

type recordingCmd struct {
	name string
	args []string
}

func (c *recordingCmd) Run() error         { return nil }
func (c *recordingCmd) Start() error       { return nil }
func (c *recordingCmd) Wait() error        { return nil }
func (c *recordingCmd) ProcessKill() error { return nil }

func makeTarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}))
		_, err := tw.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func TestParseMetadataCommand(t *testing.T) {
	md, err := parseMetadata([]byte("plugin_id: com.example.cmd\nname: cmd\nversion: 1.0.0\nruntime: python3\ncommand: [\"python3\", \"main.py\", \"--flag\"]\n"))
	require.NoError(t, err)
	require.Equal(t, []string{"python3", "main.py", "--flag"}, md.Command)

	_, err = parseMetadata([]byte("plugin_id: com.example.old\nname: old\nversion: 1.0.0\nruntime: node\nentrypoint: index.js\n"))
	require.ErrorContains(t, err, "entrypoint")

	_, err = parseMetadata([]byte("plugin_id: com.example.empty\nname: empty\nversion: 1.0.0\n"))
	require.ErrorContains(t, err, "command")
}

func TestLaunchExecutesDeclaredCommand(t *testing.T) {
	m, _, _ := makeManager(t, nil, nil)
	var got *recordingCmd
	m.deps.command = func(name string, args ...string) managerCmd {
		got = &recordingCmd{name: name, args: args}
		return got
	}
	md := PluginMetadata{PluginID: "com.example.cmd", Name: "cmd", Version: "1.0.0", Runtime: "node", Command: []string{"node", "main.py"}}
	dir := t.TempDir()
	require.NoError(t, m.launch(context.Background(), md, dir, ""))
	require.NotNil(t, got)
	require.Equal(t, m.runtimes["node"], got.name)
	require.Equal(t, []string{"main.py"}, got.args)
	_ = dir
}

func TestInstallTarballWithoutLockfileSkipsNpm(t *testing.T) {
	archive := makeTarball(t, map[string]string{
		"metadata.yaml": "plugin_id: com.example.tar\nname: tar\nversion: 1.0.0\nruntime: node\ncommand: [\"node\", \"main.py\"]\n",
		"main.py":       "print(1)\n",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer srv.Close()
	m, _, _ := makeManager(t, nil, func(context.Context, *gen.RegisterRequest) (*gen.RegisterResponse, error) {
		return &gen.RegisterResponse{}, nil
	})
	var calls []string
	m.deps.command = func(name string, args ...string) managerCmd {
		calls = append(calls, name)
		return &recordingCmd{name: name, args: args}
	}
	require.NoError(t, m.Start(context.Background()))
	defer func() { _ = m.Stop(context.Background()) }()
	require.NoError(t, m.Install(context.Background(), InstallOptions{Source: "market", URL: srv.URL + "/plugin.tar.gz"}))
	require.NotContains(t, calls, "npm")
	require.Contains(t, calls, m.runtimes["node"])
}

func TestDownloadTarballRejectsTraversal(t *testing.T) {
	archive := makeTarball(t, map[string]string{"../escape.txt": "bad"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer srv.Close()
	m := NewManager(t.TempDir(), nil)
	dest := t.TempDir()
	err := m.downloadTarball(context.Background(), srv.URL, dest)
	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(filepath.Dir(dest), "escape.txt"))
	require.True(t, os.IsNotExist(statErr))
}
