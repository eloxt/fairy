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

	// Subscribe only to active bot ID presence so background unread refreshes on Bots
	// never tear down active form edits or open memory dialogs.
	activeBotID := ui.NewMemo(func() string {
		id := sh.App.SelectedBotID.Get()
		if id == "" {
			return ""
		}
		for _, b := range sh.App.Bots.Get() {
			if b.ID == id {
				return b.ID
			}
		}
		return ""
	})

	ui.ScrollView().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Surface),
		s.BorderWidth(0, 0, 0, 1),
		s.BorderColor(s.Palette.Border),
	).Children(func() {
		ui.Dynamic(func() {
			botID := activeBotID.Get()
			bot := sh.App.BotByID(botID)
			if bot == nil {
				ui.Box().Style(s.Padding(16)).Children(func() {
					ui.Text("未选择 Bot").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
				})
				return
			}
			b := *bot

			nameSig := ui.NewSignal(b.Name)
			avatarSig := ui.NewSignal(b.Avatar)
			bioSig := ui.NewSignal(b.Bio)
			promptSig := ui.NewSignal(b.SystemPrompt)
			autoMemSig := ui.NewSignal(b.AutoMemoryEnabled)
			pinnedSig := ui.NewSignal(b.IsPinned)

			initialModelLabel := "系统默认模型"
			for _, m := range sh.App.Models.Peek() {
				if m.IsEnabled && m.Provider != protocol.ProviderEmbedding && b.ModelID != nil && *b.ModelID == m.ID {
					initialModelLabel = m.DisplayName
					break
				}
			}
			selectedModelSig := ui.NewSignal(initialModelLabel)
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
						ui.Dynamic(func() {
							modelOptions := []string{"系统默认模型"}
							for _, m := range sh.App.Models.Get() {
								if m.IsEnabled && m.Provider != protocol.ProviderEmbedding {
									modelOptions = append(modelOptions, m.DisplayName)
								}
							}
							ui.Select(selectedModelSig, modelOptions).Style(s.Grow(1))
						})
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
							selLabel := selectedModelSig.Peek()
							var matchedID string
							for _, m := range sh.App.Models.Peek() {
								if m.IsEnabled && m.Provider != protocol.ProviderEmbedding && m.DisplayName == selLabel {
									matchedID = m.ID
									break
								}
							}
							if matchedID != "" {
								req.ModelID = &matchedID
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
