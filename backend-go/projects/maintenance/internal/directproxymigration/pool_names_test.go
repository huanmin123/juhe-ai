package directproxymigration

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPoolNameSuffixSequence(t *testing.T) {
	want := map[int]string{
		1:   "",
		2:   "（单成员池）",
		3:   "（单成员池 2）",
		4:   "（单成员池 3）",
		100: "（单成员池 99）",
	}
	for attempt, suffix := range want {
		if got := poolNameSuffix(attempt); got != suffix {
			t.Fatalf("poolNameSuffix(%d) = %q, want %q", attempt, got, suffix)
		}
	}
}

func TestChoosePoolNameConflictSuffixAndExhaustion(t *testing.T) {
	base := "主代理"
	used := map[string]bool{
		base:              true,
		base + "（单成员池）":   true,
		base + "（单成员池 2）": true,
	}
	got, attempt, err := choosePoolName(base, used, MaxPoolNameRunes, MaxPoolNameAttempts)
	if err != nil {
		t.Fatalf("choose err: %v", err)
	}
	if attempt != 4 || got != base+"（单成员池 3）" {
		t.Fatalf("got (%q, attempt %d), want 第 4 次候选", got, attempt)
	}

	// 第 100 次候选可用（99 个冲突）。
	used = map[string]bool{}
	for i := 1; i <= 99; i++ {
		used[poolNameCandidate(base, i, MaxPoolNameRunes)] = true
	}
	got, attempt, err = choosePoolName(base, used, MaxPoolNameRunes, MaxPoolNameAttempts)
	if err != nil {
		t.Fatalf("99 次冲突后应选第 100 次候选: %v", err)
	}
	if attempt != 100 || got != base+"（单成员池 99）" {
		t.Fatalf("got (%q, attempt %d), want 第 100 次候选", got, attempt)
	}

	// 100 个冲突（第 1..100 次候选全占用）→ 耗尽错误。
	used[got] = true
	_, _, err = choosePoolName(base, used, MaxPoolNameRunes, MaxPoolNameAttempts)
	if err == nil || !errors.Is(err, ErrPoolNameExhausted) {
		t.Fatalf("100 次冲突应返回 ErrPoolNameExhausted，got %v", err)
	}
}

func TestPoolNameLengthTruncation(t *testing.T) {
	longBase := strings.Repeat("长", MaxPoolNameRunes+50)
	used := map[string]bool{}
	name, attempt, err := choosePoolName(longBase, used, MaxPoolNameRunes, MaxPoolNameAttempts)
	if err != nil {
		t.Fatalf("choose err: %v", err)
	}
	if attempt != 1 {
		t.Fatalf("无冲突应一次选中，got attempt=%d", attempt)
	}
	if utf8.RuneCountInString(name) != MaxPoolNameRunes {
		t.Fatalf("主名截断后长度 = %d rune, want %d", utf8.RuneCountInString(name), MaxPoolNameRunes)
	}
	// 截断后的主名冲突 → 第 2 次候选带后缀且总长仍 ≤ 上限。
	used[name] = true
	name2, attempt2, err := choosePoolName(longBase, used, MaxPoolNameRunes, MaxPoolNameAttempts)
	if err != nil {
		t.Fatalf("choose err: %v", err)
	}
	if attempt2 != 2 {
		t.Fatalf("want attempt 2, got %d", attempt2)
	}
	if utf8.RuneCountInString(name2) > MaxPoolNameRunes {
		t.Fatalf("带后缀候选长度 = %d > %d", utf8.RuneCountInString(name2), MaxPoolNameRunes)
	}
	if !strings.HasSuffix(name2, "（单成员池）") {
		t.Fatalf("候选 %q 缺少冲突后缀", name2)
	}
	// 第 100 次候选（最长数字后缀）也须满足长度上限。
	candidate100 := poolNameCandidate(longBase, 100, MaxPoolNameRunes)
	if utf8.RuneCountInString(candidate100) > MaxPoolNameRunes {
		t.Fatalf("第 100 次候选长度超限: %d", utf8.RuneCountInString(candidate100))
	}
	if !strings.HasSuffix(candidate100, "（单成员池 99）") {
		t.Fatalf("第 100 次候选后缀不符: %q", candidate100)
	}
}
