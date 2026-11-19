package custompatch

import (
	"strings"
	"testing"
)

func TestValidateCommand(t *testing.T) {
	if _, err := ValidateCommand("   \n "); err == nil {
		t.Error("blank command must be rejected")
	}
	if _, err := ValidateCommand(strings.Repeat("a", MaxCommandBytes+1)); err == nil {
		t.Error("oversized command must be rejected")
	}
	if _, err := ValidateCommand(strings.Repeat("a", MaxCommandBytes)); err != nil {
		t.Errorf("command at the limit must be accepted: %v", err)
	}
	if _, err := ValidateCommand("echo \x00 hi"); err == nil {
		t.Error("NUL must be rejected")
	}
	if _, err := ValidateCommand("echo \xff\xfe"); err == nil {
		t.Error("invalid UTF-8 must be rejected")
	}
	got, err := ValidateCommand("a\r\nb\rc")
	if err != nil || got != "a\nb\nc" {
		t.Errorf("CRLF normalisation: got %q, %v", got, err)
	}
}

func TestNormalizeTimeout(t *testing.T) {
	for in, want := range map[int]int{-5: DefaultTimeoutSec, 0: DefaultTimeoutSec, 10: MinTimeoutSec, 600: 600, 99999: MaxTimeoutSec} {
		if got := NormalizeTimeout(in); got != want {
			t.Errorf("NormalizeTimeout(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestSHA256Hex(t *testing.T) {
	// echo -n abc | sha256sum
	const want = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got := SHA256Hex("abc"); got != want {
		t.Errorf("SHA256Hex = %s", got)
	}
}
