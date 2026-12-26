package repository

import (
	"testing"

	"GOSpeak/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func openRoomTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Room{}); err != nil {
		t.Fatalf("migrate room: %v", err)
	}
	return db
}

func TestRoomRepository_List_FiltersDomainUUID(t *testing.T) {
	db := openRoomTestDB(t)
	rooms := []model.Room{
		{Name: "lobby", DomainUUID: "domain-a"},
		{Name: "lobby", DomainUUID: "domain-b"},
		{Name: "general"},
	}
	if err := db.Create(&rooms).Error; err != nil {
		t.Fatalf("seed rooms: %v", err)
	}

	repo := NewRoomRepository(db)
	got, total, err := repo.List(1, 100, "", "domain-a")
	if err != nil {
		t.Fatalf("List domain-a: %v", err)
	}
	if total != 1 || len(got) != 1 {
		t.Fatalf("expected 1 domain-a room, got total=%d rooms=%d", total, len(got))
	}
	if got[0].DomainUUID != "domain-a" || got[0].Name != "lobby" {
		t.Fatalf("unexpected room: %+v", got[0])
	}

	all, allTotal, err := repo.List(1, 100, "", "")
	if err != nil {
		t.Fatalf("List all: %v", err)
	}
	if allTotal != 3 || len(all) != 3 {
		t.Fatalf("expected all 3 rooms, got total=%d rooms=%d", allTotal, len(all))
	}
}

func TestRoomRepository_GetByUUIDs(t *testing.T) {
	db := openRoomTestDB(t)
	rooms := []model.Room{
		{Name: "r1", DomainUUID: "d1"},
		{Name: "r2", DomainUUID: "d1"},
		{Name: "r3", DomainUUID: "d2"},
	}
	if err := db.Create(&rooms).Error; err != nil {
		t.Fatalf("seed rooms: %v", err)
	}
	repo := NewRoomRepository(db)

	empty, err := repo.GetByUUIDs(nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("GetByUUIDs(nil) = (%v, %v), want empty non-nil map", empty, err)
	}
	got, err := repo.GetByUUIDs([]string{rooms[0].UUID, rooms[2].UUID, "missing"})
	if err != nil {
		t.Fatalf("GetByUUIDs: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("GetByUUIDs returned %d rooms, want 2", len(got))
	}
	if got[rooms[0].UUID] == nil || got[rooms[0].UUID].Name != "r1" {
		t.Fatalf("missing or wrong room for %s", rooms[0].UUID)
	}
	if got[rooms[2].UUID] == nil || got[rooms[2].UUID].Name != "r3" {
		t.Fatalf("missing or wrong room for %s", rooms[2].UUID)
	}
}

func TestRoomAndMuteAutoMigrateAddsQueryIndexes(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Room{}, &model.Mute{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var roomIndexes []struct{ Name string }
	if err := db.Raw("PRAGMA index_list('room')").Scan(&roomIndexes).Error; err != nil {
		t.Fatal(err)
	}
	found := false
	for _, idx := range roomIndexes {
		if idx.Name == "idx_room_domain_created" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing idx_room_domain_created on room; got %+v", roomIndexes)
	}
	var muteIndexes []struct{ Name string }
	if err := db.Raw("PRAGMA index_list('mutes')").Scan(&muteIndexes).Error; err != nil {
		t.Fatal(err)
	}
	found = false
	for _, idx := range muteIndexes {
		if idx.Name == "idx_mutes_expires_at" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing idx_mutes_expires_at on mutes; got %+v", muteIndexes)
	}
}

func TestRoomRepository_ListPlatform_OnlyPlatformRooms(t *testing.T) {
	db := openRoomTestDB(t)
	rooms := []model.Room{
		{Name: "domain-lobby", DomainUUID: "domain-a"},
		{Name: "general"},
	}
	if err := db.Create(&rooms).Error; err != nil {
		t.Fatalf("seed rooms: %v", err)
	}

	repo := NewRoomRepository(db)
	got, total, err := repo.ListPlatform(1, 100, "")
	if err != nil {
		t.Fatalf("ListPlatform: %v", err)
	}
	if total != 1 || len(got) != 1 || got[0].DomainUUID != "" || got[0].Name != "general" {
		t.Fatalf("expected only platform room, got total=%d rooms=%+v", total, got)
	}
}
