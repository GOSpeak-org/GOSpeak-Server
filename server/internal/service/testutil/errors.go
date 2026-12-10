// Package testutil 提供 service 子包测试共用的断言辅助。
package testutil

import (
	"errors"
	"testing"

	"GOSpeak/internal/pkg"
)

// CheckAppErrCode 断言 err 是指定错误码的 *pkg.AppError。
func CheckAppErrCode(t *testing.T, err error, code pkg.ErrCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %d, got nil", code)
	}
	var appErr *pkg.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *pkg.AppError, got %T: %v", err, err)
	}
	if appErr.Code != code {
		t.Fatalf("expected error code %d, got %d: %s", code, appErr.Code, appErr.Message)
	}
}
