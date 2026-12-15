//go:build !windows

package usagespooldrain

import "testing"

const fileShareRead = 0

func holdFileHandle(t *testing.T, _ string, _ uint32) func() {
	t.Helper()
	t.Fatal("文件共享句柄仅在 Windows 可用")
	return nil
}
