package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// defaultNodeBin 是宿主统一提供的默认 Node 路径，官方镜像把 Node 安装在此处。
const defaultNodeBin = "/opt/gospeak/runtimes/node/bin/node"

// defaultRuntimePaths 是宿主内置运行时表；runtimes.yaml 可覆盖或新增条目。
var defaultRuntimePaths = map[string]string{
	"node": defaultNodeBin,
}

func runtimeManifestPath(root string) string {
	return filepath.Join(root, "runtimes.yaml")
}

// loadRuntimeManifest 合并宿主默认运行时与可选的 runtimes.yaml 覆盖：运行时名 -> 解释器绝对路径。
func loadRuntimeManifest(path string) (map[string]string, error) {
	out := make(map[string]string, len(defaultRuntimePaths))
	for name, bin := range defaultRuntimePaths {
		if info, err := os.Stat(bin); err == nil && !info.IsDir() {
			out[name] = bin
		}
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var raw map[string]string
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse runtime manifest: %w", err)
	}
	for name, bin := range raw {
		name = strings.TrimSpace(name)
		bin = strings.TrimSpace(bin)
		if name == "" || bin == "" {
			return nil, errors.New("runtime manifest: empty name or path")
		}
		if !filepath.IsAbs(bin) {
			return nil, fmt.Errorf("runtime manifest: %s path must be absolute: %q", name, bin)
		}
		info, err := os.Stat(bin)
		if err != nil || info.IsDir() {
			return nil, fmt.Errorf("runtime manifest: %s executable not found: %s", name, bin)
		}
		out[name] = bin
	}
	return out, nil
}

func (m *Manager) resolveRuntime(md PluginMetadata) (string, error) {
	if len(md.Command) == 0 || md.Command[0] != md.Runtime {
		return "", fmt.Errorf("metadata: command must start with declared runtime %q", md.Runtime)
	}
	bin, ok := m.runtimes[md.Runtime]
	if !ok {
		return "", fmt.Errorf("runtime %q unavailable: expected %s or an entry in %s", md.Runtime, defaultRuntimePaths[md.Runtime], runtimeManifestPath(m.rootDir))
	}
	return bin, nil
}

// npmBinary 优先使用与托管 node 同目录的 npm，保证工具链版本一致。
func (m *Manager) npmBinary() string {
	if node, ok := m.runtimes["node"]; ok {
		candidate := filepath.Join(filepath.Dir(node), "npm")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return "npm"
}

// installDeps 由平台按插件声明的运行时统一安装依赖。
func (m *Manager) installDeps(ctx context.Context, dir string, md PluginMetadata) error {
	switch md.Runtime {
	case "node":
		if _, err := os.Stat(filepath.Join(dir, "package-lock.json")); err == nil {
			return m.npmInstall(ctx, dir, md)
		}
	case "python3":
		if _, err := os.Stat(filepath.Join(dir, "requirements.txt")); err == nil {
			bin, err := m.resolveRuntime(md)
			if err != nil {
				return err
			}
			cmd := m.deps.command(bin, "-m", "pip", "install", "--no-input", "-r", "requirements.txt")
			if realCmd, ok := cmd.(*execCmd); ok {
				realCmd.cmd.Dir = dir
			}
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("pip install: %w", err)
			}
		}
	}
	return nil
}
