package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func renderCommandPalette(sh *ShellUI) {
	// Cmd/Ctrl+K opens the quick switcher & global message search palette
	ui.Shortcut(ui.Cmd, ui.KeyK, func() {
		if sh.App.Gate.Peek() != model.GateReady {
			return
		}
		sh.PaletteState.Open.Set(!sh.PaletteState.Open.Peek())
	})

	// Watch palette query to execute live backend global message search
	ui.Watch(func() string {
		if !sh.PaletteState.Open.Get() {
			return ""
		}
		return strings.TrimSpace(sh.PaletteState.Query.Get())
	}, func(q, _ string) {
		if len([]rune(q)) < 2 {
			sh.GlobalSearchHits.Set(nil)
			return
		}
		go func(query string) {
			resp, err := sh.App.Client.SearchMessages(context.Background(), query, nil, 12)
			if err != nil {
				return
			}
			sh.App.RunOnUI(func() {
				if strings.TrimSpace(sh.PaletteState.Query.Peek()) == query {
					sh.GlobalSearchHits.Set(resp.Hits)
				}
			})
		}(q)
	})

	items := ui.NewMemoFunc(func() []command.Item {
		var out []command.Item
		for _, b := range sh.App.Bots.Get() {
			detail := truncateText(b.Bio, 48)
			if detail == "" {
				detail = "切换到助手对话"
			}
			out = append(out, command.Item{
				ID:       "bot:" + b.ID,
				Title:    "助手 · " + b.Name,
				Detail:   detail,
				Keywords: b.Name + " bot 助手 " + b.Bio,
			})
		}

		for _, hit := range sh.GlobalSearchHits.Get() {
			out = append(out, command.Item{
				ID:       fmt.Sprintf("msg:%s:%d", hit.Message.BotID, hit.Message.Seq),
				Title:    fmt.Sprintf("消息 [%s #%d] %s", hit.BotName, hit.Message.Seq, truncateText(hit.Snippet, 42)),
				Detail:   formatShortTime(hit.Message.CreatedAt),
				Keywords: hit.Snippet + " " + hit.BotName + " " + hit.Message.Content,
			})
		}

		out = append(out,
			command.Item{
				ID:       "action:new_bot",
				Title:    "新建助手",
				Detail:   sh.ShortcutLabel("⌘N", "Ctrl+N"),
				Keywords: "new create bot 新建 助手",
			},
			command.Item{
				ID:       "action:find",
				Title:    "在当前对话中查找",
				Detail:   sh.ShortcutLabel("⌘F", "Ctrl+F"),
				Keywords: "find search chat 查找 搜索 对话",
			},
			command.Item{
				ID:       "action:toggle_sidebar",
				Title:    "切换左栏图标模式",
				Detail:   sh.ShortcutLabel("⌘\\", "Ctrl+\\"),
				Keywords: "sidebar compact rail 左侧栏 仅图标 展开",
			},
			command.Item{
				ID:       "action:toggle_inspector",
				Title:    "切换右侧栏",
				Detail:   sh.ShortcutLabel("⌘⇧\\", "Ctrl+Shift+\\"),
				Keywords: "inspector memory 记忆 面板",
			},
			command.Item{
				ID:       "action:settings",
				Title:    "打开设置",
				Detail:   sh.ShortcutLabel("⌘,", "Ctrl+,"),
				Keywords: "settings usage profile 设置 用量 画像",
			},
		)
		if u := sh.App.CurrentUser.Get(); u != nil && u.Role.IsAdmin() {
			out = append(out, command.Item{
				ID:       "action:admin",
				Title:    "打开管理后台",
				Detail:   "模型、用户、系统与全站用量",
				Keywords: "admin owner 管理 后台 审核 模型",
			})
		}
		return out
	}, nil)

	command.Palette(sh.PaletteState, items, func(id string) {
		switch {
		case strings.HasPrefix(id, "bot:"):
			botID := strings.TrimPrefix(id, "bot:")
			sh.ActiveRoute.Set(RouteChat)
			go func() { _ = sh.App.SelectBot(context.Background(), botID) }()
		case strings.HasPrefix(id, "msg:"):
			parts := strings.Split(id, ":")
			if len(parts) == 3 {
				botID := parts[1]
				if seq, err := strconv.ParseInt(parts[2], 10, 64); err == nil {
					sh.ActiveRoute.Set(RouteChat)
					go func() { _ = sh.App.JumpToMessage(context.Background(), botID, seq) }()
				}
			}
		case id == "action:new_bot":
			sh.NewBotDialogOpen.Set(true)
		case id == "action:find":
			if sh.ActiveRoute.Peek() != RouteChat {
				return
			}
			sh.ChatSearchOpen.Set(!sh.ChatSearchOpen.Peek())
		case id == "action:toggle_sidebar":
			if sh.ActiveRoute.Peek() != RouteChat {
				return
			}
			sh.ToggleSidebar()
		case id == "action:toggle_inspector":
			if sh.ActiveRoute.Peek() != RouteChat {
				return
			}
			sh.InspectorOpen.Set(!sh.InspectorOpen.Peek())
		case id == "action:settings":
			sh.ActiveRoute.Set(RouteSettings)
			go func() {
				_ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil)
				_ = sh.App.LoadMyUsage(context.Background())
			}()
		case id == "action:admin":
			sh.ActiveRoute.Set(RouteAdmin)
			go func() { _ = sh.App.LoadAdminAll(context.Background()) }()
		}
	})
}
