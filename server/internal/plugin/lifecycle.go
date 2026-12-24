package plugin

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"GOSpeak/internal/logger"
	"GOSpeak/internal/plugin/gen"

	"google.golang.org/grpc"
)

const (
	maxArchiveBytes   = 64 << 20
	maxExtractedBytes = 256 << 20
)

type InstallOptions struct {
	Source  string
	URL     string
	Ref     string
	Version string
}

func registrationStatePath(root string) string {
	return filepath.Join(root, "runtime", "state", "_registrations.json")
}

func (m *Manager) fetchPlugin(ctx context.Context, opts InstallOptions, dest string) (PluginMetadata, string, error) {
	if err := validatePluginID(filepath.Base(dest)); err != nil {
		return PluginMetadata{}, "", err
	}
	if strings.TrimSpace(opts.URL) == "" {
		return PluginMetadata{}, "", errors.New("plugin source url is required")
	}
	tmpParent := filepath.Dir(dest)
	if err := os.MkdirAll(tmpParent, 0o755); err != nil {
		return PluginMetadata{}, "", err
	}
	staging, err := os.MkdirTemp(tmpParent, ".install-")
	if err != nil {
		return PluginMetadata{}, "", err
	}
	if err := m.runFetch(ctx, opts, staging); err != nil {
		return PluginMetadata{}, "", err
	}
	raw, err := os.ReadFile(filepath.Join(staging, "metadata.yaml"))
	if err != nil {
		return PluginMetadata{}, "", fmt.Errorf("read metadata: %w", err)
	}
	md, err := parseMetadata(raw)
	if err != nil {
		return PluginMetadata{}, "", err
	}
	if err := validatePluginID(md.PluginID); err != nil {
		return PluginMetadata{}, "", err
	}
	if err := os.RemoveAll(dest); err != nil {
		return PluginMetadata{}, "", err
	}
	if err := os.Rename(staging, dest); err != nil {
		return PluginMetadata{}, "", err
	}
	return md, dest, nil
}

func (m *Manager) runFetch(ctx context.Context, opts InstallOptions, dest string) error {
	source := strings.TrimSpace(opts.URL)
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		return m.downloadTarball(ctx, source, dest)
	}
	cmd := m.deps.command("git", "clone", "--depth", "1", source, dest)
	return cmd.Run()
}

func (m *Manager) downloadTarball(ctx context.Context, rawURL, dest string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("fetch plugin archive: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch plugin archive: status %d", resp.StatusCode)
	}
	gz, err := gzip.NewReader(io.LimitReader(resp.Body, maxArchiveBytes))
	if err != nil {
		return fmt.Errorf("plugin archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var extracted int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("plugin archive: %w", err)
		}
		name := filepath.Clean(filepath.FromSlash(hdr.Name))
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("plugin archive: unsafe entry %q", hdr.Name)
		}
		target := filepath.Join(dest, name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || extracted+hdr.Size > maxExtractedBytes {
				return errors.New("plugin archive too large")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(f, io.LimitReader(tr, hdr.Size))
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			extracted += hdr.Size
		default:
			return fmt.Errorf("plugin archive: unsupported entry %q", hdr.Name)
		}
	}
	return normalizeArchiveRoot(dest)
}

// normalizeArchiveRoot 兼容带单一顶层目录的 tarball（如 GitHub 归档），把含
// metadata.yaml 的那一层内容提升到 dest 根，使后续按插件根读取文件保持一致。
func normalizeArchiveRoot(dest string) error {
	if _, err := os.Stat(filepath.Join(dest, "metadata.yaml")); err == nil {
		return nil
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		return err
	}
	var root string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dest, entry.Name(), "metadata.yaml")); err == nil {
			if root != "" {
				return errors.New("plugin archive has multiple metadata roots")
			}
			root = filepath.Join(dest, entry.Name())
		}
	}
	if root == "" {
		return nil
	}
	nested, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range nested {
		if err := os.Rename(filepath.Join(root, entry.Name()), filepath.Join(dest, entry.Name())); err != nil {
			return err
		}
	}
	return os.Remove(root)
}

func (m *Manager) npmInstall(ctx context.Context, dir string, md PluginMetadata) error {
	args := []string{"ci"}
	if md.NPMRegistry != "" {
		args = append(args, "--registry", md.NPMRegistry)
	}
	args = append(args, md.NPMArgs...)
	cmd := m.deps.command(m.npmBinary(), args...)
	if realCmd, ok := cmd.(*execCmd); ok {
		realCmd.cmd.Dir = dir
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("npm ci: %w", err)
	}
	return nil
}

func (m *Manager) Install(ctx context.Context, opts InstallOptions) error {
	m.mu.Lock()
	started := m.started
	m.mu.Unlock()
	if !started {
		return errors.New("plugin manager is not started")
	}
	staging := filepath.Join(m.binDir(), ".install-target-"+strconvFormat(opts.URL))
	md, stagedDir, err := m.fetchPlugin(ctx, opts, staging)
	if err != nil {
		if removeErr := os.RemoveAll(staging); removeErr != nil {
			logger.WithComponent("plugin").Warnf("cleanup staging dir %s failed: %v", staging, removeErr)
		}
		return m.pluginFailure("install", opts.URL, err)
	}
	if err := m.installDeps(ctx, stagedDir, md); err != nil {
		if removeErr := os.RemoveAll(stagedDir); removeErr != nil {
			logger.WithComponent("plugin").Warnf("cleanup staged dir %s failed: %v", stagedDir, removeErr)
		}
		return m.pluginFailure("install", md.PluginID, err)
	}
	m.mu.Lock()
	m.lastInstall[md.PluginID] = opts
	m.mu.Unlock()
	finalDir := m.pluginDir(md.PluginID)
	if err := os.RemoveAll(finalDir); err != nil {
		return err
	}
	if err := os.Rename(stagedDir, finalDir); err != nil {
		return err
	}
	if err := m.launch(ctx, md, finalDir, opts.Source); err != nil {
		return m.pluginFailure("launch", md.PluginID, err)
	}
	return nil
}

func strconvFormat(s string) string {
	sum := 0
	for _, r := range s {
		sum = sum*31 + int(r)
	}
	if sum < 0 {
		sum = -sum
	}
	return fmt.Sprintf("%x", sum)
}

func (m *Manager) pluginFailure(stage, id string, err error) error {
	logger.WithComponent("plugin").Warnf("%s plugin %s failed: %v (skipped)", stage, id, err)
	return fmt.Errorf("%s plugin %s: %w", stage, id, err)
}

func (m *Manager) launch(ctx context.Context, md PluginMetadata, dir, source string) error {
	m.stopPluginByID(md.PluginID)
	credPath := filepath.Join(m.credDir(), md.PluginID)
	if err := os.MkdirAll(filepath.Dir(credPath), 0o755); err != nil {
		return err
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := lis.Addr().(*net.TCPAddr).Port
	if err := os.WriteFile(credPath, []byte(fmt.Sprintf("127.0.0.1:%d\n", port)), 0o600); err != nil {
		lis.Close()
		return err
	}
	srv := grpc.NewServer()
	regSrv := &registrationServer{m: m, pluginID: md.PluginID, heartbeat: make(chan struct{}, 16)}
	if m.register != nil {
		resp, err := m.register(ctx, &gen.RegisterRequest{
			PluginId: md.PluginID, Name: md.Name, Version: md.Version,
		})
		if err != nil {
			logger.WithComponent("plugin").Warnf("register callback %s: %v", md.PluginID, err)
		} else {
			regSrv.apiEndpoint = resp.GetApiEndpoint()
		}
	}
	gen.RegisterRegistrationServiceServer(srv, regSrv)
	go func() { _ = srv.Serve(lis) }()
	stateDir := filepath.Join(m.stateDir(), md.PluginID)
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		srv.Stop()
		return err
	}
	interpreter, err := m.resolveRuntime(md)
	if err != nil {
		return err
	}
	env := append(os.Environ(), credentialEnvName+"="+credPath, stateEnvName+"="+stateDir)
	cmd := m.deps.command(interpreter, md.Command[1:]...)
	if realCmd, ok := cmd.(*execCmd); ok {
		realCmd.cmd.Dir = dir
		realCmd.cmd.Env = env
	}
	runCtx, cancel := context.WithCancel(context.Background())
	inst := &pluginInstance{
		pluginID: md.PluginID, metadata: md, dir: dir, credPath: credPath,
		server: srv, cmd: cmd, cancel: cancel, status: instanceRunning,
	}
	client, closeConn, err := m.deps.dial(net.JoinHostPort("127.0.0.1", fmt.Sprintf("%d", port)))
	if err != nil {
		cancel()
		srv.Stop()
		return err
	}
	inst.client = client
	inst.closeConn = closeConn
	m.mu.Lock()
	m.instances[md.PluginID] = inst
	m.registrations[md.PluginID] = true
	if _, ok := m.lastInstall[md.PluginID]; !ok {
		m.lastInstall[md.PluginID] = InstallOptions{Source: source}
	}
	m.cancel = cancel
	if err := m.saveRegistrationsLocked(); err != nil {
		logger.WithComponent("plugin").Warnf("persist registration %s: %v", md.PluginID, err)
	}
	m.mu.Unlock()
	if err := cmd.Start(); err != nil {
		m.stopPluginByID(md.PluginID)
		return fmt.Errorf("start plugin process: %w", err)
	}
	m.upsertRegistration(md.PluginID, md, source)
	m.recordRestart()
	go m.monitor(runCtx, inst, regSrv)
	return nil
}

func (m *Manager) stopPluginByID(id string) {
	m.mu.Lock()
	inst := m.instances[id]
	delete(m.instances, id)
	m.mu.Unlock()
	if inst != nil {
		m.stopInstance(context.Background(), inst)
	}
}

func (m *Manager) Upgrade(ctx context.Context, pluginID string) error {
	if err := validatePluginID(pluginID); err != nil {
		return err
	}
	m.mu.Lock()
	opts := m.lastInstall[pluginID]
	m.mu.Unlock()
	return m.Install(ctx, InstallOptions{Source: opts.Source, URL: opts.URL, Ref: opts.Ref, Version: opts.Version})
}

func (m *Manager) Reload(ctx context.Context, pluginID string) error {
	if err := validatePluginID(pluginID); err != nil {
		return err
	}
	m.mu.Lock()
	inst := m.instances[pluginID]
	m.mu.Unlock()
	if inst == nil {
		return fmt.Errorf("plugin %s is not installed", pluginID)
	}
	md := inst.metadata
	dir := inst.dir
	m.stopPluginByID(pluginID)
	return m.launch(ctx, md, dir, "")
}

func (m *Manager) Uninstall(ctx context.Context, pluginID string) error {
	if err := validatePluginID(pluginID); err != nil {
		return err
	}
	m.stopPluginByID(pluginID)
	if err := os.RemoveAll(m.pluginDir(pluginID)); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.registrations, pluginID)
	delete(m.lastInstall, pluginID)
	err := m.saveRegistrationsLocked()
	m.mu.Unlock()
	m.deleteRegistration(pluginID)
	logger.WithComponent("plugin:" + pluginID).Info("plugin uninstalled, state preserved")
	return err
}

func (m *Manager) Enable(ctx context.Context, pluginID string) error {
	return m.setEnabled(pluginID, true)
}
func (m *Manager) Disable(ctx context.Context, pluginID string) error {
	return m.setEnabled(pluginID, false)
}

func (m *Manager) setEnabled(pluginID string, enabled bool) error {
	if err := validatePluginID(pluginID); err != nil {
		return err
	}
	m.mu.Lock()
	m.registrations[pluginID] = enabled
	if err := m.saveRegistrationsLocked(); err != nil {
		m.mu.Unlock()
		return err
	}
	inst := m.instances[pluginID]
	if inst != nil {
		if enabled {
			inst.status = instanceRunning
		} else {
			inst.status = instanceStopped
		}
	}
	m.mu.Unlock()
	m.setRegistrationEnabled(pluginID, enabled)
	return nil
}

func (m *Manager) IsEnabled(pluginID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	enabled, ok := m.registrations[pluginID]
	return !ok || enabled
}
