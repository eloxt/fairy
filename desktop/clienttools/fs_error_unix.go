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
	case errors.Is(err, syscall.ELOOP):
		return ctTf("ct.fs.symlink_loop", action)
	case errors.Is(err, syscall.ENAMETOOLONG):
		return ctTf("ct.fs.name_too_long", action)
	case errors.Is(err, syscall.ENOSPC):
		return ctTf("ct.fs.no_space", action)
	case errors.Is(err, syscall.EROFS):
		return ctTf("ct.fs.read_only", action)
	default:
		return ctTf("ct.fs.generic", action)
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
