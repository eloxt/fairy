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

	ui.Column().Style(
		s.Width(282),
		s.NoShrink(true),
		s.Height(s.Fill),
		s.Background(inspectorSurfaceColor(sh.IsMacOS())),
		s.BorderWidth(0, 0, 0, 1),
		s.BorderColor(s.Palette.Border),
	).Children(func() {
		// Docked top segmented switch: 记忆 (default) | 设置
		topBar := ui.Row().Style(
			s.Width(s.Fill),
			s.Height(48),
			s.NoShrink(true),
			s.Padding(0, 14),
			s.Align(s.Center),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		)
		if sh.IsMacOS() {
			topBar.DragWindow()
		}
		topBar.Children(func() {
			ui.Segmented(sh.InspectorTab, "记忆", "设置").
				FillEqually().
				Label("右侧栏视图").
				Style(s.Width(s.Fill))
		})

		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				botID := activeBotID.Get()
				bot := sh.App.BotByID(botID)
				if bot == nil {
					ui.Box().Style(s.Padding(16)).Children(func() {
						ui.Text("未选择助手").Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
					})
					return
				}
				b := *bot

				// Local form signals bound once per activeBotID (unaffected by background unread refreshes)
				nameSig := ui.NewSignal(b.Name)
				avatarSig := ui.NewSignal(b.Avatar)
				bioSig := ui.NewSignal(b.Bio)
				promptSig := ui.NewSignal(b.SystemPrompt)
				autoMemSig := ui.NewSignal(b.AutoMemoryEnabled)
				pinnedSig := ui.NewSignal(b.IsPinned)
				initialModelID := ""
				if b.ModelID != nil {
					initialModelID = *b.ModelID
				}
				selectedModelID := ui.NewSignal(initialModelID)
				saving := ui.NewSignal(false)
				saveNote := ui.NewSignal("")
				saveErr := ui.NewSignal("")

				ui.Box().Style(s.Width(s.Fill), s.Padding(12, 14)).Children(func() {
					ui.Dynamic(func() {
						if sh.InspectorTab.Get() == InspectorTabConfig {
							renderInspectorConfigTab(sh, b, nameSig, avatarSig, bioSig, promptSig, selectedModelID, autoMemSig, pinnedSig, saving, saveNote, saveErr, deleteConfirmOpen)
							return
						}
						botIDCopy := b.ID
						renderMemoryPanel(sh, protocol.MemoryScopeBot, &botIDCopy, sh.App.BotMemory, true)
					})
				})

				// Delete custom Bot AlertDialog with exact isolation warning
				platformAlertDialog(
					sh,
					deleteConfirmOpen,
					"删除助手“"+b.Name+"”？",
					"删除该助手将同时永久清空其所有聊天记录与该助手专属记忆（不影响您的全局个人画像与其他助手）。此操作不可撤销。",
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
	})
}

func renderInspectorConfigTab(
	sh *ShellUI,
	b protocol.BotDTO,
	nameSig, avatarSig, bioSig, promptSig, selectedModelID *ui.Signal[string],
	autoMemSig, pinnedSig, saving *ui.Signal[bool],
	saveNote, saveErr *ui.Signal[string],
	deleteConfirmOpen *ui.Signal[bool],
) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		ui.Field("名称", func() {
			ui.TextInput(nameSig).Style(s.Width(s.Fill))
		})
		ui.Field("头像字符", func() {
			ui.TextInput(avatarSig).Placeholder("留空则取名称首字").Style(s.Width(s.Fill))
		})
		ui.Field("简介", func() {
			ui.TextInput(bioSig).Placeholder("选填").Style(s.Width(s.Fill))
		})
		ui.Field("模型", func() {
			ui.Dynamic(func() {
				models := sh.App.Models.Get()
				ids := []string{""}
				idToLabel := map[string]string{"": "跟随平台默认"}
				for _, m := range models {
					if m.IsEnabled && m.Provider != protocol.ProviderEmbedding {
						ids = append(ids, m.ID)
						idToLabel[m.ID] = m.DisplayName
					}
				}
				ui.SelectNamed(selectedModelID, ids, func(v string) string {
					if lbl, ok := idToLabel[v]; ok {
						return lbl
					}
					return "跟随平台默认"
				}).Style(s.Width(s.Fill))
			})
		})
		ui.Field("System Prompt", func() {
			ui.TextArea(promptSig).Lines(4, 7).Style(s.Width(s.Fill))
		})

		kvRow("自动记忆", func() {
			ui.Switch(autoMemSig, "")
		})
		kvRow("侧栏置顶", func() {
			ui.Switch(pinnedSig, "")
		})

		ui.Show(func() bool { return saveErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), saveErr)
		})
		ui.Show(func() bool { return saveNote.Get() != "" }, func() {
			ui.Text(saveNote).Style(s.FontSize(11.5), s.TextColor(s.Palette.Success))
		})

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.MarginTop(6)).Children(func() {
			if !b.IsDefault {
				dangerSoftBtn(sh, "删除助手", func() {
					deleteConfirmOpen.Set(true)
				})
			} else {
				ui.Box()
			}
			primaryActionBtn(sh, "保存", saving, func() {
				n := strings.TrimSpace(nameSig.Peek())
				if n == "" {
					saveNote.Set("")
					saveErr.Set("助手名称不能为空")
					return
				}
				saveErr.Set("")
				saveNote.Set("")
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
				if mid := strings.TrimSpace(selectedModelID.Peek()); mid != "" {
					req.ModelID = &mid
				} else {
					req.ClearModelID = true
				}
				go func() {
					_, err := sh.App.UpdateBot(context.Background(), b.ID, req)
					sh.App.RunOnUI(func() {
						saving.Set(false)
						if err != nil {
							saveErr.Set("保存失败：" + err.Error())
							return
						}
						saveErr.Set("")
						saveNote.Set("已保存")
					})
				}()
			})
		})
	})
}
