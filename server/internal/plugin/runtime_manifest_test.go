package plugin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"GOSpeak/internal/plugin/gen"
)

func TestParseMetadataRequiresMatchingRuntime(t *testing.T) {
	md, err := parseMetadata([]byte("plugin_id: com.example.ok\nname: ok\nversion: 1.0.0\nruntime: node\ncommand: [\"node\", \"index.js\"]\n"))
	require.NoError(t, err)
	require.Equal(t, "node", md.Runtime)

	_, err = parseMetadata([]byte("plugin_id: com.example.bad\nname: bad\nversion: 1.0.0\nruntime: node\ncommand: [\"python3\", \"main.py\"]\n"))
	require.ErrorContains(t, err, "runtime")

	_, err = parseMetadata([]byte("plugin_id: com.example.none\nname: none\nversion: 1.0.0\ncommand: [\"node\", \"index.js\"]\n"))
	require.ErrorContains(t, err, "runtime")
}

func TestLoadRuntimeManifest(t *testing.T) {
	oldDefaults := defaultRuntimePaths
	defaultRuntimePaths = map[string]string{}
	t.Cleanup(func() { defaultRuntimePaths = oldDefaults })
	root := t.TempDir()
	bin := filepath.Join(root, "node")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755))
	path := filepath.Join(root, "runtimes.yaml")
	require.NoError(t, os.WriteFile(path, []byte("node: "+bin+"\n"), 0o600))

	table, err := loadRuntimeManifest(path)
	require.NoError(t, err)
	require.Equal(t, bin, table["node"])

	_, err = loadRuntimeManifest(filepath.Join(root, "missing.yaml"))
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("node: relative/node\n"), 0o600))
	_, err = loadRuntimeManifest(path)
	require.ErrorContains(t, err, "absolute")
}

func TestDefaultRuntimePathAndOverride(t *testing.T) {
	oldDefaults := defaultRuntimePaths
	t.Cleanup(func() { defaultRuntimePaths = oldDefaults })
	root := t.TempDir()
	defaultBin := filepath.Join(root, "default-node")
	overrideBin := filepath.Join(root, "custom-node")
	require.NoError(t, os.WriteFile(defaultBin, []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, os.WriteFile(overrideBin, []byte("#!/bin/sh\n"), 0o755))
	defaultRuntimePaths = map[string]string{"node": defaultBin}
	manifest := filepath.Join(root, "runtimes.yaml")

	table, err := loadRuntimeManifest(manifest)
	require.NoError(t, err)
	require.Equal(t, defaultBin, table["node"])

	require.NoError(t, os.WriteFile(manifest, []byte("node: "+overrideBin+"\n"), 0o600))
	table, err = loadRuntimeManifest(manifest)
	require.NoError(t, err)
	require.Equal(t, overrideBin, table["node"])
}

func TestLaunchUsesManifestRuntime(t *testing.T) {
	m, _, _ := makeManager(t, nil, nil)
	manifestBin := filepath.Join(t.TempDir(), "managed-node")
	require.NoError(t, os.WriteFile(manifestBin, []byte("#!/bin/sh\n"), 0o755))
	m.runtimes["python3"] = manifestBin
	var got *recordingCmd
	m.deps.command = func(name string, args ...string) managerCmd {
		got = &recordingCmd{name: name, args: args}
		return got
	}
	md := PluginMetadata{
		PluginID: "com.example.manifest", Name: "manifest", Version: "1.0.0",
		Runtime: "python3", Command: []string{"python3", "main.py"},
	}
	require.NoError(t, m.launch(context.Background(), md, t.TempDir(), ""))
	require.Equal(t, manifestBin, got.name)
	require.Equal(t, []string{"main.py"}, got.args)
}

func newRecoveryManager(t *testing.T, root string) *Manager {
	t.Helper()
	m := NewManager(root, func(context.Context, *gen.RegisterRequest) (*gen.RegisterResponse, error) {
		return &gen.RegisterResponse{}, nil
	})
	m.heartbeatInterval = 40 * time.Millisecond
	m.heartbeatTimeout = 150 * time.Millisecond
	m.shutdownTimeout = 500 * time.Millisecond
	m.deps.command = func(name string, args ...string) managerCmd {
		return &managerFakeCmd{name: name, args: args}
	}
	m.deps.dial = func(endpoint string) (gen.RegistrationServiceClient, func() error, error) {
		return &managerHealthyRegistrationClient{}, func() error { return nil }, nil
	}
	return m
}

func TestStatePersistsInstallOptionsAndRecoversOnRestart(t *testing.T) {
	repo := newManagerTestRepo(t, metadataFor("com.example.recover"))
	root := t.TempDir()
	binDir := filepath.Join(root, "testbin")
	gitLog := filepath.Join(root, "git.log")
	npmLog := filepath.Join(root, "npm.log")
	writeManagerScripts(t, binDir, gitLog, npmLog)
	fakeNode := filepath.Join(binDir, "node")
	require.NoError(t, os.WriteFile(fakeNode, []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "runtimes.yaml"), []byte("node: "+fakeNode+"\n"), 0o600))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	m1 := newRecoveryManager(t, root)
	require.NoError(t, m1.Start(context.Background()))
	require.NoError(t, m1.Install(context.Background(), InstallOptions{Source: "market", URL: managerTestRepoURL(repo), Ref: "v1"}))
	require.NoError(t, m1.Stop(context.Background()))

	m2 := newRecoveryManager(t, root)
	require.NoError(t, m2.Start(context.Background()))
	defer func() { _ = m2.Stop(context.Background()) }()
	inst := m2.instances["com.example.recover"]
	require.NotNil(t, inst, "enabled plugin should be relaunched on restart")
	require.Equal(t, "market", m2.lastInstall["com.example.recover"].Source)
	require.Equal(t, managerTestRepoURL(repo), m2.lastInstall["com.example.recover"].URL)
	require.Equal(t, "v1", m2.lastInstall["com.example.recover"].Ref)
}
