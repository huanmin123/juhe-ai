package directproxymigration

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrPoolNameExhausted 表示单个代理的池名候选在 MaxPoolNameAttempts 次尝试
// 内全部与现有池重名（迁移事务必须整体回滚，人工处理）。
var ErrPoolNameExhausted = errors.New("代理池名候选在最大尝试次数内全部冲突")

// poolNameSuffix 返回第 attempt 次尝试（1 起）的冲突后缀：第 1 次用原名，
// 第 2 次「（单成员池）」，第 3 次起「（单成员池 2）」「（单成员池 3）」…
func poolNameSuffix(attempt int) string {
	switch {
	case attempt <= 1:
		return ""
	case attempt == 2:
		return "（单成员池）"
	default:
		return "（单成员池 " + strconv.Itoa(attempt-1) + "）"
	}
}

// truncatePoolBaseRunes 按 Unicode rune 截断主名，使「主名+后缀」长度 ≤
// maxRunes。
func truncatePoolBaseRunes(base, suffix string, maxRunes int) string {
	remaining := maxRunes - len([]rune(suffix))
	if remaining < 0 {
		remaining = 0
	}
	runes := []rune(base)
	if len(runes) > remaining {
		runes = runes[:remaining]
	}
	return string(runes)
}

// poolNameCandidate 生成第 attempt 次尝试的池名候选（主名按 maxRunes 截断）。
func poolNameCandidate(base string, attempt, maxRunes int) string {
	suffix := poolNameSuffix(attempt)
	return truncatePoolBaseRunes(base, suffix, maxRunes) + suffix
}

// choosePoolName 在 usedNames 中为代理名 base 选择首个未占用的池名候选。
// 最多尝试 maxAttempts 次；耗尽返回 ErrPoolNameExhausted（调用方回滚）。
func choosePoolName(base string, usedNames map[string]bool, maxRunes, maxAttempts int) (name string, attempt int, err error) {
	if maxRunes <= 0 {
		maxRunes = MaxPoolNameRunes
	}
	if maxAttempts <= 0 {
		maxAttempts = MaxPoolNameAttempts
	}
	for i := 1; i <= maxAttempts; i++ {
		candidate := poolNameCandidate(base, i, maxRunes)
		if !usedNames[candidate] {
			return candidate, i, nil
		}
	}
	return "", 0, fmt.Errorf("%w（代理名 %q，最多 %d 次）", ErrPoolNameExhausted, strings.TrimSpace(base), maxAttempts)
}

// isPoolNameConflict 报告代理基础池名是否已被占用（不含截断后的复杂后缀
// 规划；用于 Preflight 冲突清单）。
func isPoolNameConflict(base string, usedNames map[string]bool, maxRunes int) bool {
	return usedNames[poolNameCandidate(base, 1, maxRunes)]
}
