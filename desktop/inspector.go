package main

import (
	"context"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

func renderInspector(sh *ShellUI) {
	deleteConfirmOpen := ui.NewSignal(false)

	ui.ScrollView().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Surface),
		s.BorderWidth(0, 0, 0, 1),
		s.BorderColor(s.Palette.Border),
	).Children(func() {
		ui.Dynamic(func() {
			bot := sh.App.SelectedBot()
			if bot == nil {
				ui.Box().Style(s.Padding(16)).Children(func() {
					ui.Text("未选择 Bot").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
				})
				return
			}
			b := *bot
			models := sh.App.Models.Get()

			nameSig := ui.NewSignal(b.Name)
			avatarSig := ui.NewSignal(b.Avatar)
			bioSig := ui.NewSignal(b.Bio)
			promptSig := ui.NewSignal(b.SystemPrompt)
			autoMemSig := ui.NewSignal(b.AutoMemoryEnabled)
			pinnedSig := ui.NewSignal(b.IsPinned)

			modelOptions := []string{"系统默认模型"}
			nameToID := map[string]string{}
			currentModelLabel := "系统默认模型"
			for _, m := range models {
				if m.IsEnabled {
					modelOptions = append(modelOptions, m.DisplayName)
					nameToID[m.DisplayName] = m.ID
					if b.ModelID != nil && *b.ModelID == m.ID {
						currentModelLabel = m.DisplayName
					}
				}
			}
			selectedModelSig := ui.NewSignal(currentModelLabel)
			saving := ui.NewSignal(false)
			saveNote := ui.NewSignal("")

			ui.Column().Style(s.Width(s.Fill), s.Padding(14), s.Gap(16)).Children(func() {
				// Section 1: Bot Configuration
				ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					sectionTitle("Bot 信息与配置")
					ui.Row().Style(s.Gap(8)).Children(func() {
						ui.TextInput(avatarSig).Placeholder("✨").Label("头像").Style(s.Width(64))
						ui.TextInput(nameSig).Label("名称").Style(s.Grow(1))
					})
					ui.TextInput(bioSig).Placeholder("简介").Label("简介")
					ui.TextArea(promptSig).Lines(3, 6).Placeholder("系统提示词 (System Prompt)").Label("System Prompt")

					ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Text("模型").Style(s.FontSize(12))
						ui.Select(selectedModelSig, modelOptions).Style(s.Grow(1))
					})

					ui.Toggle(autoMemSig, "开启自动记忆提取")
					ui.Checkbox(pinnedSig, "在侧边栏置顶")

					ui.Show(func() bool { return saveNote.Get() != "" }, func() {
						ui.Text(saveNote).Style(s.FontSize(11), s.TextColor(s.Palette.Success))
					})

					ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.PrimaryButton("保存配置").Disabled(saving).OnClick(func() {
							n := strings.TrimSpace(nameSig.Peek())
							if n == "" {
								return
							}
							saving.Set(true)
							av := strings.TrimSpace(avatarSig.Peek())
							bio := strings.TrimSpace(bioSig.Peek())
							pr := promptSig.Peek()
							auto := autoMemSig.Peek()
							pin := pinnedSig.Peek()
							req := protocol.UpdateBotRequest{
								Name:              &n,
								Avatar:            &av,
								Bio:               &bio,
								SystemPrompt:      &pr,
								AutoMemoryEnabled: &auto,
								IsPinned:          &pin,
							}
							if id, ok := nameToID[selectedModelSig.Peek()]; ok {
								req.ModelID = &id
							} else {
								req.ClearModelID = true
							}
							go func() {
								_, err := sh.App.UpdateBot(context.Background(), b.ID, req)
								sh.App.RunOnUI(func() {
									saving.Set(false)
									if err == nil {
										saveNote.Set("配置已保存")
									}
								})
							}()
						})

						if !b.IsDefault {
							ui.Button("删除 Bot").Style(s.TextColor(s.Palette.Danger)).OnClick(func() {
								deleteConfirmOpen.Set(true)
							})
						}
					})
				})

				ui.Divider()

				// Section 2: Bot-Scoped Memory Panel (with Meter, CRUD, 409, Revisions, Blocklist)
				botIDCopy := b.ID
				renderMemoryPanel(sh, protocol.MemoryScopeBot, &botIDCopy, sh.App.BotMemory)
			})

			// Delete Bot AlertDialog with exact isolation warning
			ui.AlertDialog(
				deleteConfirmOpen,
				"删除 Bot“"+b.Name+"”？",
				"删除该 Bot 将同时永久清空其所有聊天记录与该 Bot 专属记忆（不影响您的全局个人画像与其他 Bot）。此操作不可撤销。",
				ui.AlertButton{Label: "取消"},
				ui.AlertButton{
					Label:       "确认删除",
					Destructive: true,
					OnClick: func() {
						go func() { _ = sh.App.DeleteBot(context.Background(), b.ID) }()
					},
				},
			)
		})
	})
}
