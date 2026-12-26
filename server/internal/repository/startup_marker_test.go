package repository

import (
	"testing"

	"GOSpeak/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestStartupMarker_UpsertAndRead(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.StartupMarker{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	got, err := GetStartupMarker(db, "seed.permissions")
	if err != nil {
		t.Fatalf("missing marker: %v", err)
	}
	if got != "" {
		t.Fatalf("missing marker = %q, want empty", got)
	}

	if err := SetStartupMarker(db, "seed.permissions", "v1"); err != nil {
		t.Fatalf("set v1: %v", err)
	}
	if got, _ := GetStartupMarker(db, "seed.permissions"); got != "v1" {
		t.Fatalf("marker = %q, want v1", got)
	}

	// upsert 覆盖同一 key，而不是插入重复行。
	if err := SetStartupMarker(db, "seed.permissions", "v2"); err != nil {
		t.Fatalf("set v2: %v", err)
	}
	if got, _ := GetStartupMarker(db, "seed.permissions"); got != "v2" {
		t.Fatalf("marker = %q, want v2", got)
	}
	var count int64
	if err := db.Model(&model.StartupMarker{}).Where("marker_key = ?", "seed.permissions").Count(&count).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("marker rows = %d, want 1", count)
	}
}
