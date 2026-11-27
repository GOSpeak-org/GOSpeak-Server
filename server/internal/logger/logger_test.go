package logger

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
)

func TestInitJSONAndLevel(t *testing.T) {
	var buf bytes.Buffer
	if err := Init(Options{Level: "debug", Format: "json", Output: "stdout", Production: true}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	L().SetOutput(&buf)
	L().SetFormatter(&logrus.JSONFormatter{})

	WithComponent("Test").WithField("k", "v").Info("hello")
	line := buf.String()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &m); err != nil {
		t.Fatalf("json: %v line=%q", err, line)
	}
	if m["msg"] != "hello" {
		t.Fatalf("msg=%v", m["msg"])
	}
	if m["component"] != "Test" {
		t.Fatalf("component=%v", m["component"])
	}
	if m["k"] != "v" {
		t.Fatalf("k=%v", m["k"])
	}
}

func TestInitRejectsBadLevel(t *testing.T) {
	if err := Init(Options{Level: "nope"}); err == nil {
		t.Fatal("expected error")
	}
}

func TestInitFileOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	if err := Init(Options{Level: "info", Format: "text", Output: "file", FilePath: path}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	Info("file-line")
	_ = Close()

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "file-line") {
		t.Fatalf("log file content=%q", b)
	}

	// 日志里含 token/IP/user_uuid，权限必须是 0600（同机其他用户不可读）。
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("log file mode = %#o, want 0600", got)
	}
}

// 历史版本按 0644 创建的日志文件，重新打开时必须被收紧到 0600。
func TestOpenLogFileTightensExistingPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions are not enforced on windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.log")
	if err := os.WriteFile(path, []byte("old-line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}

	f, err := openLogFile(path)
	if err != nil {
		t.Fatalf("openLogFile: %v", err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("legacy log file mode = %#o, want 0600", got)
	}
}

func TestNormalizeDefaults(t *testing.T) {
	dev := normalizeOptions(Options{Production: false})
	if dev.Level != "debug" || dev.Format != "text" {
		t.Fatalf("dev defaults: %+v", dev)
	}
	prod := normalizeOptions(Options{Production: true})
	if prod.Level != "info" || prod.Format != "json" {
		t.Fatalf("prod defaults: %+v", prod)
	}
}
