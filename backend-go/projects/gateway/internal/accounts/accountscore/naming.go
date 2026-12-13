package accountscore

import "strconv"

// MaxAccountNameLength 是 accounts.name 的写入上界（与 accounts 门面
// maxAccountNameLength 同源）：批量编号名截断时保留编号后缀完整。
const MaxAccountNameLength = 128

// BatchNumberedNames 生成批量/族成员的编号内部名 `<base>-1` … `<base>-N`，
// 超长时截断 base 并保留编号后缀。父子账户子账户名复用同一算法（设计
// §4.4），保证 P3 批量创建与 P2b 导入导出生成的名字一致。
func BatchNumberedNames(base string, count int) []string {
	names := make([]string, 0, count)
	baseRunes := []rune(base)
	for index := 1; index <= count; index++ {
		suffix := "-" + strconv.Itoa(index)
		suffixRunes := []rune(suffix)
		name := base + suffix
		if len(baseRunes)+len(suffixRunes) > MaxAccountNameLength {
			keep := MaxAccountNameLength - len(suffixRunes)
			if keep > len(baseRunes) {
				keep = len(baseRunes)
			}
			if keep < 0 {
				keep = 0
			}
			name = string(baseRunes[:keep]) + suffix
		}
		names = append(names, name)
	}
	return names
}
