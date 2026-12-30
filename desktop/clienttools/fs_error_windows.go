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
		action = ctT("ct.fs.action_access")
	}
	switch {
	case err == nil:
		return ctTf("ct.fs.failed", action)
	case errors.Is(err, context.Canceled):
		return ctTf("ct.fs.canceled", action)
	case errors.Is(err, context.DeadlineExceeded):
		return ctTf("ct.fs.timeout", action)
	case errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT):
		return ctTf("ct.fs.not_exist", action)
	case errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM):
		return ctTf("ct.fs.permission", action)
	case errors.Is(err, syscall.ENOTDIR):
		return ctTf("ct.fs.not_dir", action)
	case errors.Is(err, syscall.EISDIR):
		return ctTf("ct.fs.is_dir", action)
	case errors.Is(err, syscall.ENAMETOOLONG):
		return ctTf("ct.fs.name_too_long", action)
	default:
		return ctTf("ct.fs.generic", action)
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
