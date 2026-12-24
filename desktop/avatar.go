package main

import (
	"errors"
	"io"
	"os"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	_ "golang.org/x/image/webp" // Register WebP decoder for ui.DecodeBitmap alongside PNG/JPEG.

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func defaultPickAvatarFile() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:       "选择头像图片",
		ButtonLabel: "选择",
		Filters: []mygo.FileFilter{
			{
				Name:       "图片 (PNG / JPEG / WebP)",
				Extensions: []string{"png", "jpg", "jpeg", "webp"},
				MIMETypes:  []string{"image/png", "image/jpeg", "image/webp"},
			},
		},
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return strings.TrimSpace(paths[0]), nil
}

// readAndValidateAvatarFile safely checks file size before reading and validates PNG/JPEG/WebP magic bytes.
func readAndValidateAvatarFile(path string) ([]byte, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, errors.New("无法读取所选图片文件")
	}
	if info.IsDir() {
		return nil, errors.New("请选择有效的图片文件")
	}
	if info.Size() > int64(protocol.MaxUserAvatarBytes) {
		return nil, errors.New("头像文件大小不能超过 2 MB")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("无法打开所选图片文件")
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, int64(protocol.MaxUserAvatarBytes)+1))
	if err != nil {
		return nil, errors.New("读取图片文件失败")
	}
	if _, err := model.ValidateAvatarBytes(data); err != nil {
		return nil, err
	}
	return data, nil
}

func (sh *ShellUI) decodedAvatarBitmap(snap model.UserAvatarSnapshot) *ui.Bitmap {
	if sh == nil {
		return nil
	}
	if len(snap.Data) == 0 {
		sh.avatarMu.Lock()
		sh.avatarBitmap = nil
		sh.avatarBitmapVer = snap.Version
		sh.avatarBitmapLen = 0
		sh.avatarMu.Unlock()
		return nil
	}
	sh.avatarMu.Lock()
	if sh.avatarBitmap != nil && sh.avatarBitmapVer == snap.Version && sh.avatarBitmapLen == len(snap.Data) {
		bmp := sh.avatarBitmap
		sh.avatarMu.Unlock()
		return bmp
	}
	sh.avatarMu.Unlock()

	bmp, err := ui.DecodeBitmapScaled(snap.Data, 256)
	if err != nil {
		return nil
	}
	sh.avatarMu.Lock()
	sh.avatarBitmap = bmp
	sh.avatarBitmapVer = snap.Version
	sh.avatarBitmapLen = len(snap.Data)
	sh.avatarMu.Unlock()
	return bmp
}

// renderUserAvatarCircle renders the current user's circular avatar across Settings -> Account (64px)
// and Sidebar expanded (30px) / compact 88px rail (32px) footers, staying synchronously reactive to
// local uploads, removals, and multi-device UserEventUserUpdated SSE updates without blocking UI render.
func renderUserAvatarCircle(sh *ShellUI, size float32, fontSize float32, label string) {
	borderCol := s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(255, 255, 255, 0.09))
	fallbackBg := s.LightDark(s.Hex("#475569"), s.Hex("#3A3E4A"))

	ui.Dynamic(func() {
		u := sh.App.CurrentUser.Get()
		snap := sh.App.UserAvatar.Get()
		bmp := sh.decodedAvatarBitmap(snap)

		box := ui.Box().Style(
			s.Size(size),
			s.Radius(999),
			s.Overflow(s.Clip),
			s.BorderWidth(1),
			s.BorderColor(borderCol),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		)
		if label != "" {
			box.Label(label)
		}
		if bmp != nil {
			box.Children(func() {
				ui.Image(bmp).
					Fit(ui.Cover).
					Style(s.Size(size), s.Radius(999))
			})
			return
		}

		initial := "U"
		if u != nil {
			initial = userAvatarInitial(u.Nickname, u.Email)
		}
		box.Style(s.Background(fallbackBg)).Children(func() {
			ui.Text(initial).Style(
				s.FontSize(fontSize),
				s.FontWeight(s.Semibold),
				s.TextColor(s.Hex("#FFFFFF")),
			)
		})
	})
}
