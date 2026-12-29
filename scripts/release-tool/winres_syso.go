package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
)

const (
	winResAppName      = "Fairy"
	winResAppCopyright = "Copyright © 2026 Fairy"
	winResAppPublisher = "Fairy"
)

// syncWindowsSysoForBuild regenerates desktop/rsrc_windows_<goarch>.syso with the target
// release version (using desktop/assets/icon.ico) right before `go build` for Windows,
// replacing the file atomically and returning an idempotent restore closure that puts
// the original on-disk file back (or removes it if it did not previously exist).
func syncWindowsSysoForBuild(repoRoot, goarch, version string) (func() error, error) {
	icoPath := filepath.Join(repoRoot, "desktop", "assets", "icon.ico")
	icoBytes, err := os.ReadFile(icoPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", icoPath, err)
	}
	sysoBytes, err := buildWinResSyso(goarch, version, icoBytes)
	if err != nil {
		return nil, fmt.Errorf("build windows .syso for %s v%s: %w", goarch, version, err)
	}

	sysoPath := filepath.Join(repoRoot, "desktop", fmt.Sprintf("rsrc_windows_%s.syso", goarch))
	var (
		hadOriginal bool
		origBytes   []byte
		origMode    os.FileMode = 0o644
	)
	if info, statErr := os.Stat(sysoPath); statErr == nil {
		hadOriginal = true
		origMode = info.Mode().Perm()
		origBytes, err = os.ReadFile(sysoPath)
		if err != nil {
			return nil, fmt.Errorf("backup %s: %w", sysoPath, err)
		}
		if bytes.Equal(origBytes, sysoBytes) {
			return func() error { return nil }, nil
		}
	} else if !os.IsNotExist(statErr) {
		return nil, fmt.Errorf("stat %s: %w", sysoPath, statErr)
	}

	if err := writeFileAtomic(sysoPath, sysoBytes, origMode); err != nil {
		return nil, fmt.Errorf("write synced %s: %w", sysoPath, err)
	}

	var once sync.Once
	var restoreErr error
	restore := func() error {
		once.Do(func() {
			if hadOriginal {
				restoreErr = writeFileAtomic(sysoPath, origBytes, origMode)
				return
			}
			if err := os.Remove(sysoPath); err != nil && !os.IsNotExist(err) {
				restoreErr = err
			}
		})
		return restoreErr
	}
	return restore, nil
}

func writeFileAtomic(dst string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".syso-sync-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// icoResources splits a Windows .ico container into RT_GROUP_ICON + individual RT_ICON entries
// (byte-for-byte identical to scripts/gen-icons/main.go).
func icoResources(src []byte) ([]byte, map[uint16][]byte, error) {
	if len(src) < 6 {
		return nil, nil, fmt.Errorf("invalid ICO: too short")
	}
	le := binary.LittleEndian
	if le.Uint16(src[0:]) != 0 || le.Uint16(src[2:]) != 1 {
		return nil, nil, fmt.Errorf("invalid ICO header")
	}
	count := int(le.Uint16(src[4:]))
	end := 6 + 16*count
	if count == 0 || end > len(src) {
		return nil, nil, fmt.Errorf("invalid ICO directory")
	}
	group := make([]byte, 6, 6+14*count)
	copy(group, src[:6])
	images := make(map[uint16][]byte, count)
	for i := 0; i < count; i++ {
		entry := src[6+16*i:]
		sz := int64(le.Uint32(entry[8:]))
		off := int64(le.Uint32(entry[12:]))
		if sz == 0 || off < int64(end) || off+sz > int64(len(src)) {
			return nil, nil, fmt.Errorf("invalid ICO image %d offset/size", i+1)
		}
		id := uint16(i + 1)
		images[id] = src[off : off+sz]
		group = append(group, entry[:12]...)
		group = le.AppendUint16(group, id)
	}
	return group, images, nil
}

// buildWinResSyso emits a deterministic pure-Go COFF .syso containing icon, VS_VERSIONINFO,
// and DPI-aware manifest resources (byte-for-byte parity with scripts/gen-icons/main.go).
func buildWinResSyso(goarch, version string, icoBytes []byte) ([]byte, error) {
	arch, ok := map[string]struct{ machine, relocation uint16 }{
		"amd64": {0x8664, 0x0003}, // IMAGE_REL_AMD64_ADDR32NB
		"arm64": {0xAA64, 0x0002}, // IMAGE_REL_ARM64_ADDR32NB
	}[goarch]
	if !ok {
		return nil, fmt.Errorf("unsupported Windows arch %q", goarch)
	}

	const (
		rtIcon      = 3
		rtGroupIcon = 14
		rtVersion   = 16
		rtManifest  = 24
		langENUS    = 0x0409
	)

	group, images, err := icoResources(icoBytes)
	if err != nil {
		return nil, err
	}

	res := map[uint16]map[uint16][]byte{
		rtIcon:      images,
		rtGroupIcon: {1: group},
		rtVersion:   {1: buildVersionInfo(version, langENUS)},
		rtManifest:  {1: []byte(buildWindowsManifest(version))},
	}

	types := sortedWinResKeys(res)
	dirSize := func(n int) int { return 16 + 8*n }
	size := dirSize(len(types))
	for _, t := range types {
		size += dirSize(len(res[t])) + len(res[t])*dirSize(1)
	}
	entriesAt := size
	count := 0
	for _, t := range types {
		count += len(res[t])
	}
	dataAt := entriesAt + 16*count

	raw := make([]byte, dataAt)
	le := binary.LittleEndian
	dir := func(at, n int) { le.PutUint16(raw[at+14:], uint16(n)) }

	var relocs []uint32
	var data bytes.Buffer
	dir(0, len(types))
	next := dirSize(len(types))
	entry := entriesAt
	for i, t := range types {
		le.PutUint32(raw[16+8*i:], uint32(t))
		le.PutUint32(raw[16+8*i+4:], uint32(next)|0x80000000)
		ids := sortedWinResKeys(res[t])
		idDir := next
		dir(idDir, len(ids))
		next += dirSize(len(ids))
		for j, id := range ids {
			le.PutUint32(raw[idDir+16+8*j:], uint32(id))
			le.PutUint32(raw[idDir+16+8*j+4:], uint32(next)|0x80000000)
			dir(next, 1)
			le.PutUint32(raw[next+16:], uint32(langENUS))
			le.PutUint32(raw[next+20:], uint32(entry))
			next += dirSize(1)

			for data.Len()%8 != 0 {
				data.WriteByte(0)
			}
			le.PutUint32(raw[entry:], uint32(dataAt+data.Len()))
			le.PutUint32(raw[entry+4:], uint32(len(res[t][id])))
			relocs = append(relocs, uint32(entry))
			entry += 16
			data.Write(res[t][id])
		}
	}
	raw = append(raw, data.Bytes()...)
	for len(raw)%4 != 0 {
		raw = append(raw, 0)
	}

	var out bytes.Buffer
	const headerSize, sectionHeaderSize = 20, 40
	rawAt := headerSize + sectionHeaderSize
	relocAt := rawAt + len(raw)
	symbolsAt := relocAt + 10*len(relocs)
	_ = binary.Write(&out, le, struct {
		Machine, Sections                   uint16
		Time, Symbols, SymbolCount          uint32
		OptionalHeaderSize, Characteristics uint16
	}{arch.machine, 1, 0, uint32(symbolsAt), 1, 0, 0})
	_ = binary.Write(&out, le, struct {
		Name                                        [8]byte
		VirtualSize, VirtualAddress, RawSize, RawAt uint32
		RelocAt, LineNumbersAt                      uint32
		Relocs, LineNumbers                         uint16
		Characteristics                             uint32
	}{[8]byte{'.', 'r', 's', 'r', 'c'}, 0, 0, uint32(len(raw)), uint32(rawAt), uint32(relocAt), 0, uint16(len(relocs)), 0, 0x40000040})
	out.Write(raw)
	for _, r := range relocs {
		_ = binary.Write(&out, le, r)
		_ = binary.Write(&out, le, uint32(0))
		_ = binary.Write(&out, le, arch.relocation)
	}
	out.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	_ = binary.Write(&out, le, uint32(0))
	_ = binary.Write(&out, le, uint16(1))
	_ = binary.Write(&out, le, uint16(0))
	out.Write([]byte{3, 0})
	_ = binary.Write(&out, le, uint32(4))
	return out.Bytes(), nil
}

func sortedWinResKeys[V any](m map[uint16]V) []uint16 {
	keys := make([]uint16, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func parseWinVersion(v string) [4]uint16 {
	var out [4]uint16
	v, _, _ = strings.Cut(strings.TrimPrefix(strings.TrimSpace(v), "v"), "-")
	for i, part := range strings.SplitN(v, ".", 4) {
		n, _ := strconv.Atoi(part)
		out[i] = uint16(n)
	}
	return out
}

func buildWindowsManifest(version string) string {
	v := parseWinVersion(version)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity type="win32" name="%s" version="%d.%d.%d.%d" processorArchitecture="*"/>
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
    </application>
  </compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
      <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2</dpiAwareness>
      <activeCodePage xmlns="http://schemas.microsoft.com/SMI/2019/WindowsSettings">UTF-8</activeCodePage>
    </windowsSettings>
  </application>
</assembly>
`, fairyAppIdentifier, v[0], v[1], v[2], v[3])
}

func buildVersionInfo(version string, langID uint16) []byte {
	v := parseWinVersion(version)
	fixed := make([]byte, 52)
	le := binary.LittleEndian
	le.PutUint32(fixed[0:], 0xFEEF04BD)
	le.PutUint32(fixed[4:], 0x00010000)
	le.PutUint32(fixed[8:], uint32(v[0])<<16|uint32(v[1]))
	le.PutUint32(fixed[12:], uint32(v[2])<<16|uint32(v[3]))
	copy(fixed[16:24], fixed[8:16])
	le.PutUint32(fixed[24:], 0x3F)
	le.PutUint32(fixed[32:], 0x00040004)
	le.PutUint32(fixed[36:], 1)

	exe := "Fairy.exe"
	var table []verNode
	for _, kv := range [][2]string{
		{"CompanyName", winResAppPublisher},
		{"FileDescription", winResAppName},
		{"FileVersion", version},
		{"InternalName", exe},
		{"LegalCopyright", winResAppCopyright},
		{"OriginalFilename", exe},
		{"ProductName", winResAppName},
		{"ProductVersion", version},
		{"MyGoIdentifier", fairyAppIdentifier},
	} {
		text := utf16.Encode([]rune(kv[1] + "\x00"))
		val := make([]byte, 2*len(text))
		for i, u := range text {
			le.PutUint16(val[2*i:], u)
		}
		table = append(table, verNode{key: kv[0], text: true, value: val, valueLen: len(text)})
	}
	tables := []verNode{{key: fmt.Sprintf("%04x%04x", langID, 1200), text: true, children: table}}
	translation := []byte{byte(langID), byte(langID >> 8), 0xB0, 0x04}
	root := verNode{
		key: "VS_VERSION_INFO", value: fixed, valueLen: len(fixed),
		children: []verNode{
			{key: "StringFileInfo", text: true, children: tables},
			{key: "VarFileInfo", text: true, children: []verNode{{key: "Translation", value: translation, valueLen: len(translation)}}},
		},
	}
	return root.encode()
}

type verNode struct {
	key      string
	text     bool
	value    []byte
	valueLen int
	children []verNode
}

func (n verNode) encode() []byte {
	b := make([]byte, 6)
	for _, u := range utf16.Encode([]rune(n.key + "\x00")) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	pad := func() {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
	}
	pad()
	b = append(b, n.value...)
	for _, child := range n.children {
		pad()
		b = append(b, child.encode()...)
	}
	binary.LittleEndian.PutUint16(b[0:], uint16(len(b)))
	binary.LittleEndian.PutUint16(b[2:], uint16(n.valueLen))
	if n.text {
		binary.LittleEndian.PutUint16(b[4:], 1)
	}
	return b
}
