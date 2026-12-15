package usagespooldrain

import (
	"testing"

	"golang.org/x/sys/windows"
)

const fileShareRead = windows.FILE_SHARE_READ

// holdFileHandle 以指定共享模式保持文件句柄打开（dwShareMode=0 阻断
// ReadFile；仅 FILE_SHARE_READ 时可读但 DeleteFile 因缺共享删除位失败）。
func holdFileHandle(t *testing.T, path string, shareMode uint32) func() {
	t.Helper()
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(path),
		windows.GENERIC_READ|windows.GENERIC_WRITE, shareMode, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Skipf("打开文件句柄失败（环境限制）: %v", err)
	}
	return func() { _ = windows.CloseHandle(handle) }
}
