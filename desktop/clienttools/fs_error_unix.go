//go:build !windows

package clienttools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
)

// sanitizeFSError maps low-level filesystem / process-start errors into fixed, user-safe
// Chinese messages without ever exposing raw *os.PathError paths, usernames, or host directories.
func sanitizeFSError(action string, err error) string {
	if action == "" {
		action = "访问本地文件"
	}
	switch {
	case err == nil:
		return action + "失败。"
	case errors.Is(err, context.Canceled):
		return action + "已取消。"
	case errors.Is(err, context.DeadlineExceeded):
		return action + "超时。"
	case errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT):
		return action + "失败：目标文件或目录不存在。"
	case errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM):
		return action + "失败：权限不足，无法访问目标路径。"
	case errors.Is(err, syscall.ENOTDIR):
		return action + "失败：路径前缀不是有效目录。"
	case errors.Is(err, syscall.EISDIR):
		return action + "失败：目标是一个目录而非普通文件。"
	case errors.Is(err, syscall.ELOOP):
		return action + "失败：检测到无效或循环的符号链接。"
	case errors.Is(err, syscall.ENAMETOOLONG):
		return action + "失败：目标路径或文件名过长。"
	case errors.Is(err, syscall.ENOSPC):
		return action + "失败：磁盘空间不足。"
	case errors.Is(err, syscall.EROFS):
		return action + "失败：目标文件系统为只读。"
	default:
		return action + "失败：本机文件系统或进程操作异常。"
	}
}

func shellFallbackUserDirName() string {
	return fmt.Sprintf("fairy-uid-%d", os.Getuid())
}

func verifySafeDirOwned(path string, checkOwner bool) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	if checkOwner {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != os.Getuid() {
			return false
		}
	}
	return true
}
