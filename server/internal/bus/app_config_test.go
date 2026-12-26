package bus

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"GOSpeak/internal/config"
)

func TestInitConfigFromAppConfigWiresStoreDirFromDBPath(t *testing.T) {
	cfg := &config.Config{DBPath: filepath.Join("db", "app.db")}
	initCfg, err := InitConfigFromAppConfig(cfg, nopDeliverer{})
	if err != nil {
		t.Fatalf("InitConfigFromAppConfig: %v", err)
	}
	want := cfg.NATStoreDirPath()
	if want != filepath.Join("db", "nats") {
		t.Fatalf("precondition: NATStoreDirPath() = %q, want db/nats", want)
	}
	if initCfg.StoreDir != want {
		t.Fatalf("StoreDir = %q, want %q", initCfg.StoreDir, want)
	}
	if initCfg.WALPath != cfg.NATSWALPath() {
		t.Fatalf("WALPath = %q, want %q", initCfg.WALPath, cfg.NATSWALPath())
	}
}

func TestInitConfigFromAppConfigHonorsExplicitStoreDir(t *testing.T) {
	cfg := &config.Config{DBPath: "db/app.db", NATSStoreDir: "  /data/nats-js  "}
	initCfg, err := InitConfigFromAppConfig(cfg, nopDeliverer{})
	if err != nil {
		t.Fatalf("InitConfigFromAppConfig: %v", err)
	}
	if initCfg.StoreDir != "/data/nats-js" {
		t.Fatalf("StoreDir = %q, want /data/nats-js", initCfg.StoreDir)
	}
}

func TestInitConfigFromAppConfigRejectsInvalidEmbeddedPort(t *testing.T) {
	for _, raw := range []string{"not-a-port", "0x10", "-1", "70000"} {
		cfg := &config.Config{NATSEmbeddedPort: raw}
		if _, err := InitConfigFromAppConfig(cfg, nopDeliverer{}); err == nil {
			t.Fatalf("expected error for NATS_EMBEDDED_PORT=%q", raw)
		}
	}
}

// 回归组合根调用点：StoreDir 必须真正传进 bus.Init，否则内嵌 NATS 退回
// MkdirTemp 临时目录，auth 状态随重启丢失。
func TestInitConfigFromAppConfigStoreDirReachesEmbeddedServer(t *testing.T) {
	root := t.TempDir()
	storeDir := filepath.Join(root, "nats")
	cfg := &config.Config{DBPath: filepath.Join(root, "app.db"), NATSStoreDir: storeDir}

	initCfg, err := InitConfigFromAppConfig(cfg, nopDeliverer{})
	if err != nil {
		t.Fatalf("InitConfigFromAppConfig: %v", err)
	}

	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	rt, err := Init(initCfg)
	log.SetOutput(prev)
	if err != nil {
		t.Fatalf("bus.Init: %v", err)
	}
	if err := rt.Close(); err != nil {
		t.Fatalf("runtime close: %v", err)
	}

	got := logs.String()
	if !strings.Contains(got, "storeDir="+storeDir) {
		t.Fatalf("embedded nats did not use persistent store dir %q; logs:\n%s", storeDir, got)
	}
	if strings.Contains(got, "gospeak-nats-js-") {
		t.Fatalf("embedded nats fell back to temp store dir; logs:\n%s", got)
	}
	if _, err := os.Stat(storeDir); err != nil {
		t.Fatalf("persistent store dir %q must survive shutdown: %v", storeDir, err)
	}
	if rt.Bus == nil {
		t.Fatal("nil event bus")
	}
}
