package repository

import (
	"errors"
	"strings"
	"testing"

	"GOSpeak/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// openCountTestDB 打开一个单连接的内存 sqlite（:memory: 多连接会各自独立）。
func openCountTestDB(t *testing.T, models ...interface{}) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(models...); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	return db
}

// failCountOn 让 COUNT 查询（Dest 为 *int64）失败，用于验证分页查询在
// Count 出错时不再静默返回 total=0。Find 查询不受影响。
func failCountOn(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Callback().Query().Before("gorm:query").Register("test:fail_count", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*int64); ok {
			tx.AddError(errors.New("simulated count failure"))
		}
	}); err != nil {
		t.Fatalf("register count failure callback: %v", err)
	}
}

func TestDomainRepository_ListReturnsCountError(t *testing.T) {
	db := openCountTestDB(t, &model.Domain{})
	repo := NewDomainRepository(db)
	if err := db.Create(&model.Domain{Name: "d1", OwnerUUID: "owner-1"}).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	failCountOn(t, db)

	domains, total, err := repo.List(1, 10)
	if err == nil {
		t.Fatalf("Count 失败必须返回错误，实际 domains=%d total=%d err=nil", len(domains), total)
	}
	if !strings.Contains(err.Error(), "count domains") {
		t.Fatalf("error should carry count context, got %v", err)
	}
	if total != 0 {
		t.Fatalf("total = %d, want 0 on count failure", total)
	}
}

func TestDomainRepository_ListPublicReturnsCountError(t *testing.T) {
	db := openCountTestDB(t, &model.Domain{})
	repo := NewDomainRepository(db)
	if err := db.Create(&model.Domain{Name: "pub", OwnerUUID: "owner-1", IsPublic: true}).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	failCountOn(t, db)

	if _, total, err := repo.ListPublic(1, 10, ""); err == nil {
		t.Fatalf("Count 失败必须返回错误，total=%d", total)
	} else if !strings.Contains(err.Error(), "count public domains") {
		t.Fatalf("error should carry count context, got %v", err)
	}
}

func TestUserRepository_ListReturnsCountError(t *testing.T) {
	db := openCountTestDB(t, &model.User{})
	repo := NewUserRepository(db)
	if err := db.Create(&model.User{Name: "alice"}).Error; err != nil {
		t.Fatalf("seed user: %v", err)
	}
	failCountOn(t, db)

	if _, total, err := repo.List(1, 10, false, ""); err == nil {
		t.Fatalf("Count 失败必须返回错误，total=%d", total)
	} else if !strings.Contains(err.Error(), "count users") {
		t.Fatalf("error should carry count context, got %v", err)
	}
}

func TestRoomRepository_ListReturnsCountError(t *testing.T) {
	db := openCountTestDB(t, &model.Room{})
	repo := NewRoomRepository(db)
	if err := db.Create(&model.Room{Name: "lobby", Type: model.RoomTypeText}).Error; err != nil {
		t.Fatalf("seed room: %v", err)
	}
	failCountOn(t, db)

	if _, total, err := repo.List(1, 10, "", ""); err == nil {
		t.Fatalf("Count 失败必须返回错误，total=%d", total)
	} else if !strings.Contains(err.Error(), "count rooms") {
		t.Fatalf("error should carry count context, got %v", err)
	}
}

// TestPagedListsStillWorkWithoutInjectedFailure 防止「检查错误」的改动破坏正常分页。
func TestPagedListsStillWorkWithoutInjectedFailure(t *testing.T) {
	db := openCountTestDB(t, &model.Domain{}, &model.User{}, &model.Room{})
	if err := db.Create(&model.Domain{Name: "d1", OwnerUUID: "o1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Domain{Name: "d2", OwnerUUID: "o1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{Name: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Room{Name: "r1", Type: model.RoomTypeText}).Error; err != nil {
		t.Fatal(err)
	}

	domains, total, err := NewDomainRepository(db).List(1, 1)
	if err != nil {
		t.Fatalf("domain list: %v", err)
	}
	if len(domains) != 1 || total != 2 {
		t.Fatalf("domains=%d total=%d, want 1/2", len(domains), total)
	}
	if _, total, err := NewUserRepository(db).List(1, 10, false, ""); err != nil || total != 1 {
		t.Fatalf("user list: total=%d err=%v", total, err)
	}
	if _, total, err := NewRoomRepository(db).List(1, 10, "", ""); err != nil || total != 1 {
		t.Fatalf("room list: total=%d err=%v", total, err)
	}
}
