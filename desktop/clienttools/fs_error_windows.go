//go:build windows

package clienttools

import (
	"context"
	"errors"
	"os"
	"strings"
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
	case errors.Is(err, syscall.ENAMETOOLONG):
		return action + "失败：目标路径或文件名过长。"
	default:
		return action + "失败：本机文件系统或进程操作异常。"
	}
}

func shellFallbackUserDirName() string {
	raw := strings.TrimSpace(os.Getenv("USERNAME"))
	var sb strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			sb.WriteRune(r)
		}
	}
	if sb.Len() == 0 {
		return "fairy-user"
	}
	return "fairy-user-" + sb.String()
}

func verifySafeDirOwned(path string, _ bool) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}
