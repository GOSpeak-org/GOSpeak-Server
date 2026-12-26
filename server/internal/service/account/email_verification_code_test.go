package account

import (
	"crypto/rand"
	"errors"
	"regexp"
	"testing"

	"GOSpeak/internal/pkg"
)

type failingRandReader struct{}

func (failingRandReader) Read([]byte) (int, error) {
	return 0, errors.New("entropy unavailable")
}

// 随机源失败必须上抛错误，绝不能返回 000000 之类的固定验证码。
func TestGenerateNumericCode_ReturnsErrorWhenEntropyFails(t *testing.T) {
	old := rand.Reader
	rand.Reader = failingRandReader{}
	t.Cleanup(func() { rand.Reader = old })

	code, err := generateNumericCode(6)
	if err == nil {
		t.Fatalf("generateNumericCode must return an error when crypto/rand fails, got code %q", code)
	}
	if code != "" {
		t.Fatalf("code on error = %q, want empty string", code)
	}
}

// 正常路径也必须有约束：6 位数字且首位非 0（生成区间为 [100000, 999999]）。
func TestGenerateNumericCode_ReturnsSixDigitCode(t *testing.T) {
	code, err := generateNumericCode(6)
	if err != nil {
		t.Fatalf("generateNumericCode: %v", err)
	}
	if !regexp.MustCompile(`^[1-9][0-9]{5}$`).MatchString(code) {
		t.Fatalf("code = %q, want a 6-digit non-zero-leading numeric code", code)
	}
}

// SendCode 必须把随机源失败翻译成 INTERNAL_ERROR，而不是带着 000000 继续发信。
func TestSendCode_ReturnsInternalErrorWhenEntropyFails(t *testing.T) {
	svc, _ := newEmailVerificationAttemptService(t)
	old := rand.Reader
	rand.Reader = failingRandReader{}
	t.Cleanup(func() { rand.Reader = old })

	_, err := svc.SendCode("user@example.com", EmailSceneRegister, "", nil)
	if err == nil {
		t.Fatal("SendCode must fail when crypto/rand fails")
	}
	if !pkg.IsCode(err, pkg.INTERNAL_ERROR) {
		t.Fatalf("SendCode error = %v, want INTERNAL_ERROR", err)
	}
}
