package attachment

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	officeMaxEntries           = 256
	officeMaxSingleEntryBytes  = 8 * 1024 * 1024  // 8 MiB
	officeMaxTotalUncompressed = 16 * 1024 * 1024 // 16 MiB
	officeRatioCheckMinBytes   = 4 * 1024 * 1024  // 4 MiB
	officeMaxCompressionRatio  = 100
	officeAuditTimeout         = 5 * time.Second
)

// auditOfficeZip validates an OOXML (.docx/.xlsx/.pptx) ZIP container purely in memory (zero /tmp writes)
// with 5-layer Zip Bomb defenses:
//  1. Entry count <= 256
//  2. Single entry uncompressed size <= 8 MiB (both declared header and streaming read)
//  3. Total uncompressed size <= 16 MiB (both declared header and streaming read)
//  4. Compression ratio <= 100x when entry or total uncompressed > 4 MiB
//  5. Path traversal, absolute paths, backslashes, NUL bytes, and symlinks rejected + 5s timeout
//
// It also requires every entry in requiredEntries (case-insensitive) to exist in the archive.
func auditOfficeZip(ctx context.Context, data []byte, requiredEntries []string, formatLabel string) error {
	if !bytes.HasPrefix(data, zipMagic) {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("无效的 %s 压缩包格式", formatLabel))
	}

	auditCtx, cancel := context.WithTimeout(ctx, officeAuditTimeout)
	defer cancel()

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("无效的 %s 文件结构", formatLabel))
	}
	if len(zr.File) > officeMaxEntries {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s 包含过多内部条目，已拒绝上传", formatLabel))
	}

	seen := make(map[string]struct{}, len(zr.File))
	var declaredTotal uint64

	for _, f := range zr.File {
		if err := auditCtx.Err(); err != nil {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s 安全检查超时", formatLabel))
		}
		if !isSafeZipEntryPath(f.Name) {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s 包含非法内部路径，已拒绝", formatLabel))
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s 包含不支持的符号链接条目，已拒绝", formatLabel))
		}
		if f.UncompressedSize64 > officeMaxSingleEntryBytes {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s 解压体积超限，已拒绝", formatLabel))
		}
		if f.UncompressedSize64 > officeMaxTotalUncompressed-declaredTotal {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s 解压总体积超限，已拒绝", formatLabel))
		}
		declaredTotal += f.UncompressedSize64

		if f.UncompressedSize64 > officeRatioCheckMinBytes &&
			(f.CompressedSize64 == 0 || f.UncompressedSize64/f.CompressedSize64 > officeMaxCompressionRatio) {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "检测到异常压缩率，已拒绝该文档")
		}

		seen[strings.ToLower(f.Name)] = struct{}{}
	}

	for _, req := range requiredEntries {
		if _, ok := seen[strings.ToLower(req)]; !ok {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("无效的 %s 文件（缺少必要结构）", formatLabel))
		}
	}

	// Streaming verification prevents spoofed ZIP central directory sizes from bypassing Zip Bomb checks.
	var actualTotal int64
	compressedArchiveSize := uint64(len(data))
	for _, f := range zr.File {
		if err := auditCtx.Err(); err != nil {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s 安全检查超时", formatLabel))
		}
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("读取 %s 内部条目失败", formatLabel))
		}
		remaining := int64(officeMaxTotalUncompressed) - actualTotal
		if remaining < 0 {
			_ = rc.Close()
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s 解压总体积超限，已拒绝", formatLabel))
		}
		limit := int64(officeMaxSingleEntryBytes)
		if remaining < limit {
			limit = remaining
		}
		n, copyErr := io.Copy(io.Discard, io.LimitReader(rc, limit+1))
		closeErr := rc.Close()
		if copyErr != nil || closeErr != nil {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("解压校验 %s 失败", formatLabel))
		}
		if n > limit {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s 解压体积超限，已拒绝", formatLabel))
		}
		if n > officeRatioCheckMinBytes &&
			(f.CompressedSize64 == 0 || uint64(n)/f.CompressedSize64 > officeMaxCompressionRatio) {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "检测到异常压缩率，已拒绝该文档")
		}
		actualTotal += n
	}

	if actualTotal > officeRatioCheckMinBytes &&
		(compressedArchiveSize == 0 || uint64(actualTotal)/compressedArchiveSize > officeMaxCompressionRatio) {
		return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "检测到异常压缩率，已拒绝该文档")
	}
	return nil
}

func isSafeZipEntryPath(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "\\") ||
		strings.ContainsRune(name, '\\') || strings.ContainsRune(name, '\x00') || strings.Contains(name, "..") {
		return false
	}
	return true
}
