package main

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func saveTesterPNG(t *testing.T, tt *ui.Tester, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	img := tt.Image()
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	t.Logf("saved %s (%dx%d)", path, img.Bounds().Dx(), img.Bounds().Dy())
}

// TestGenerateV217BotAvatar3DVerificationShots generates 4 high-DPI (2x Retina) visual verification sheets
// when FAIRY_AVATAR_SHOTS_DIR is set (outside the git repo). Skipped automatically in normal go test runs.
func TestGenerateV217BotAvatar3DVerificationShots(t *testing.T) {
	outDir := os.Getenv("FAIRY_AVATAR_SHOTS_DIR")
	if outDir == "" {
		t.Skip("set FAIRY_AVATAR_SHOTS_DIR to render V2.17 high-DPI verification sheets")
	}

	// 1. 01_shapes_14_light_dark.png: All 14 shapes in exact 2x7 order at 64px in Light & Dark themes
	t.Run("01_shapes_14_light_dark", func(t *testing.T) {
		ResetBotAvatar3DCache()
		renderPanel := func(dark bool, title string) {
			bg := s.Hex("#FFFFFF")
			fg := s.Hex("#171717")
			sub := s.Hex("#737373")
			border := s.RGBA(0, 0, 0, 0.08)
			if dark {
				bg = s.Hex("#141414")
				fg = s.Hex("#F2F2F2")
				sub = s.Hex("#999999")
				border = s.RGBA(255, 255, 255, 0.10)
			}
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(18, 22),
				s.Gap(14),
				s.Radius(16),
				s.Background(bg),
				s.BorderWidth(1),
				s.BorderColor(border),
			).Children(func() {
				ui.Text(title).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(fg))
				for row := 0; row < 2; row++ {
					rIdx := row
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
						for col := 0; col < 7; col++ {
							sh := bot3DShapePresets[rIdx*7+col]
							cID := botColorPresets[(rIdx*7+col+1)%len(botColorPresets)].ID
							if sh.ID == "clover" {
								cID = "graphite" // highlight default Fairy clover in graphite
							}
							item := sh
							colorID := cID
							ui.Column().Style(s.Width(96), s.Align(s.Center), s.Gap(6)).Children(func() {
								box := ui.Box().Style(s.Size(72))
								box.Draw(func(p *ui.Painter, r ui.Rect) {
									pose := staticPoseForMood(item.ID, colorID, dark, 68, 72, BotMoodIdle, 0, RestPoseLookUpRight)
									vals := botAvatar3DShader.NewValues()
									drawBot3DLive(p, r, vals, pose)
								})
								ui.Text(item.DisplayName()+" ("+item.ID+")").Style(s.FontSize(11), s.TextColor(sub), s.SingleLine(true))
							})
						}
					})
				}
			})
		}

		tt := ui.NewTester(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(18), s.Gap(16), s.Background(s.Hex("#ECECEC"))).Children(func() {
				renderPanel(false, "Fairy V2.17.1 — 14 Flat Solid 3D Bot Shapes (Light · 68px @2x)")
				renderPanel(true, "Fairy V2.17.1 — 14 Flat Solid 3D Bot Shapes (Dark · 68px @2x · Pure White Graphite Flip)")
			})
		}, 820, 620)
		tt.SetScale(2)
		tt.Frame()
		saveTesterPNG(t, tt, outDir, "01_shapes_14_light_dark.png")
	})

	// 2. 02_colors_11_light_dark.png: All 11 colors on clover + cloud in Light & Dark themes
	t.Run("02_colors_11_light_dark", func(t *testing.T) {
		ResetBotAvatar3DCache()
		renderColorPanel := func(dark bool, title string) {
			bg := s.Hex("#FFFFFF")
			fg := s.Hex("#171717")
			sub := s.Hex("#737373")
			if dark {
				bg = s.Hex("#141414")
				fg = s.Hex("#F2F2F2")
				sub = s.Hex("#999999")
			}
			ui.Column().Style(s.Width(s.Fill), s.Padding(18, 20), s.Gap(14), s.Radius(16), s.Background(bg)).Children(func() {
				ui.Text(title).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(fg))
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
					for _, cp := range botColorPresets {
						colPreset := cp
						ui.Column().Style(s.Width(68), s.Align(s.Center), s.Gap(8)).Children(func() {
							for _, shapeID := range []string{"clover", "cloud"} {
								shID := shapeID
								box := ui.Box().Style(s.Size(58))
								box.Draw(func(p *ui.Painter, r ui.Rect) {
									pose := staticPoseForMood(shID, colPreset.ID, dark, 54, 58, BotMoodIdle, 0, RestPoseLookUpRight)
									vals := botAvatar3DShader.NewValues()
									drawBot3DLive(p, r, vals, pose)
								})
							}
							ui.Text(colPreset.DisplayName()).Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(fg), s.SingleLine(true))
							ui.Text(colPreset.ID).Style(s.FontSize(10), s.TextColor(sub), s.SingleLine(true))
						})
					}
				})
			})
		}

		tt := ui.NewTester(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(18), s.Gap(16), s.Background(s.Hex("#ECECEC"))).Children(func() {
				renderColorPanel(false, "Fairy V2.17.1 — 11 Vivid Solid Colors (Light · Pure Flat Fill + White Pill Eyes)")
				renderColorPanel(true, "Fairy V2.17.1 — 11 Vivid Solid Colors (Dark · Graphite #FFFFFF + #181818 Eyes)")
			})
		}, 880, 520)
		tt.SetScale(2)
		tt.Frame()
		saveTesterPNG(t, tt, outDir, "02_colors_11_light_dark.png")
	})

	// 3. 03_moods_and_gaze_matrix.png: 6 FSM moods (Light+Dark) + 5 3D hover gaze directions
	t.Run("03_moods_and_gaze_matrix", func(t *testing.T) {
		ResetBotAvatar3DCache()
		moodDefs := []struct {
			Name string
			Mood BotAvatarMood
			Col  string
		}{
			{"Idle", BotMoodIdle, "sky"},
			{"Thinking (squint)", BotMoodThinking, "violet"},
			{"Working (scan)", BotMoodWorking, "emerald"},
			{"WaitingUser (+9°)", BotMoodWaitingUser, "amber"},
			{"Completed (^ ^)", BotMoodCompleted, "coral"},
			{"Error (half-lid)", BotMoodError, "slate"},
		}
		gazeDefs := []struct {
			Name   string
			GX, GY float32
		}{
			{"Center (0, 0)", 0, 0},
			{"Look Left (-0.9, 0)", -0.9, 0},
			{"Look Right (+0.9, 0)", 0.9, 0},
			{"Look Up (0, -0.85)", 0, -0.85},
			{"Look Down (+0.6, +0.8)", 0.6, 0.8},
		}

		tt := ui.NewTester(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(18), s.Gap(16), s.Background(s.Hex("#ECECEC"))).Children(func() {
				// Top: 6 Moods Light & Dark
				for _, dark := range []bool{false, true} {
					isDark := dark
					bg := s.Hex("#FFFFFF")
					fg := s.Hex("#171717")
					sub := s.Hex("#737373")
					title := "5-State FSM Expressions (Light)"
					if isDark {
						bg = s.Hex("#141414")
						fg = s.Hex("#F2F2F2")
						sub = s.Hex("#999999")
						title = "5-State FSM Expressions (Dark)"
					}
					ui.Column().Style(s.Width(s.Fill), s.Padding(16, 20), s.Gap(12), s.Radius(16), s.Background(bg)).Children(func() {
						ui.Text(title).Style(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(fg))
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween)).Children(func() {
							for _, md := range moodDefs {
								item := md
								ui.Column().Style(s.Width(116), s.Align(s.Center), s.Gap(6)).Children(func() {
									box := ui.Box().Style(s.Size(72))
									box.Draw(func(p *ui.Painter, r ui.Rect) {
										pose := staticPoseForMood("clover", item.Col, isDark, 64, 72, item.Mood, 0, RestPoseCenter)
										vals := botAvatar3DShader.NewValues()
										drawBot3DLive(p, r, vals, pose)
									})
									ui.Text(item.Name).Style(s.FontSize(11), s.TextColor(sub), s.SingleLine(true))
								})
							}
						})
					})
				}

				// Bottom: 5 Hover 3D Gaze Directions
				ui.Column().Style(s.Width(s.Fill), s.Padding(16, 20), s.Gap(12), s.Radius(16), s.Background(s.Hex("#FFFFFF"))).Children(func() {
					ui.Text("True 3D Perspective Morphing (±20° Yaw/Pitch · Flat Solid Fill · Z-Volume Envelope · X/Y Eye Foreshortening)").Style(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(s.Hex("#171717")))
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween)).Children(func() {
						for _, gd := range gazeDefs {
							item := gd
							ui.Column().Style(s.Width(138), s.Align(s.Center), s.Gap(6)).Children(func() {
								box := ui.Box().Style(s.Size(84))
								box.Draw(func(p *ui.Painter, r ui.Rect) {
									pose := defaultBot3DPose("heart", "coral", false, 70, 84)
									pose.GazeX = item.GX
									pose.GazeY = item.GY
									pose.YawDeg = item.GX * 20.0
									pose.PitchDeg = -item.GY * 20.0
									pose.DynRollDeg = item.GX * 4.0
									vals := botAvatar3DShader.NewValues()
									drawBot3DLive(p, r, vals, pose)
								})
								ui.Text(item.Name).Style(s.FontSize(11), s.TextColor(s.Hex("#737373")), s.SingleLine(true))
							})
						}
					})
				})
			})
		}, 820, 560)
		tt.SetScale(2)
		tt.Frame()
		saveTesterPNG(t, tt, outDir, "03_moods_and_gaze_matrix.png")
	})

	// 4. 04_size_ladder_and_picker.png: Full size ladder (16..96px) + Live 3D Appearance Picker (Light & Dark)
	t.Run("04_size_ladder_and_picker", func(t *testing.T) {
		ResetBotAvatar3DCache()
		sizes := []struct {
			Dip  float32
			Name string
		}{
			{16, "16px"},
			{20, "20px"},
			{22, "22px"},
			{28, "28px Shimmer"},
			{32, "32px"},
			{40, "40px Sidebar"},
			{44, "44px Pinned"},
			{64, "64px Hero"},
			{96, "96px Dialog"},
		}
		selShapeL := ui.NewSignal("clover")
		selColL := ui.NewSignal("sky")
		selShapeD := ui.NewSignal("flower")
		selColD := ui.NewSignal("violet")

		tt := ui.NewTester(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(18), s.Gap(16), s.Background(s.Hex("#ECECEC"))).Children(func() {
				// Top: Size ladder (16px..96px)
				ui.Column().Style(s.Width(s.Fill), s.Padding(16, 20), s.Gap(12), s.Radius(16), s.Background(s.Hex("#FFFFFF"))).Children(func() {
					ui.Text("Size Ladder (16px–96px · <=24px Eye Legibility Guard · Flat Solid Fill · Rim-Free)").Style(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(s.Hex("#171717")))
					ui.Row().Style(s.Width(s.Fill), s.Align(s.End), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
						for _, sz := range sizes {
							item := sz
							ui.Column().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
								renderBot3DStaticFixed("clover", "sky", item.Dip)
								ui.Text(item.Name).Style(s.FontSize(10.5), s.TextColor(s.Hex("#737373")), s.SingleLine(true))
							})
						}
					})
				})

				// Bottom: Side-by-side Light & Dark Unified 3D Appearance Pickers (New Bot lg layout + SDF Contour Rings)
				ui.Row().Style(s.Width(s.Fill), s.Gap(16)).Children(func() {
					// Light Picker
					ui.Column().Style(s.Width(420), s.Padding(16), s.Gap(10), s.Radius(16), s.Background(s.Hex("#FFFFFF"))).Children(func() {
						ui.Text("Unified 3D Appearance Picker (Light · SDF Contour Ring)").Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Hex("#171717")))
						renderBot3DAppearancePicker(selShapeL, selColL, false, nil, s.Hex("#FFFFFF"), nil)
					})
					// Dark Picker preview rendered explicitly in dark style
					ui.Column().Style(s.Width(420), s.Padding(16), s.Gap(10), s.Radius(16), s.Background(s.Hex("#141414"))).Children(func() {
						ui.Text("Unified 3D Appearance Picker (Dark · SDF Contour Ring)").Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Hex("#F2F2F2")))
						// Render explicit dark preview card so both themes sit side by side in one PNG
						ui.Column().Style(
							s.Width(s.Fill),
							s.Radius(12),
							s.Padding(12, 12),
							s.Gap(10),
							s.Background(s.Hex("#1A1A1A")),
							s.BorderWidth(1),
							s.BorderColor(s.RGBA(255, 255, 255, 0.08)),
						).Children(func() {
							for r := 0; r < 2; r++ {
								rowIdx := r
								ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Gap(7)).Children(func() {
									for c := 0; c < 7; c++ {
										sh := bot3DShapePresets[rowIdx*7+c]
										item := sh
										box := ui.Box().Style(s.Size(46))
										box.Draw(func(p *ui.Painter, rect ui.Rect) {
											var ring uint8
											if item.ID == selShapeD.Peek() {
												ring = 2
											} else if item.ID == "sparkle" {
												ring = 1 // show hover ring state
											}
											pose := staticPoseForMood(item.ID, selColD.Peek(), true, 36, 46, BotMoodIdle, ring, RestPoseLookUpRight)
											vals := botAvatar3DShader.NewValues()
											drawBot3DLive(p, rect, vals, pose)
										})
									}
								})
							}
							ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(s.RGBA(255, 255, 255, 0.08)))
							ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
								for _, cp := range botColorPresets {
									sw := cp
									active := sw.ID == selColD.Peek()
									slot := ui.Box().Style(s.Size(28), s.Radius(999), s.Align(s.Center), s.Justify(s.Center))
									if active {
										slot.Style(s.Background(s.Hex("#1A1A1A")), s.BorderWidth(1.5), s.BorderColor(s.Hex("#999999")), s.Padding(2))
									}
									slot.Children(func() {
										ui.Box().Style(
											s.Size(24),
											s.MaxWidth(s.Fill),
											s.MaxHeight(s.Fill),
											s.Radius(999),
											s.Background(lookupBot3DMaterial(sw.ID, true).Front),
											s.BorderWidth(1),
											s.BorderColor(s.RGBA(255, 255, 255, 0.16)),
										)
									})
								}
							})
						})
					})
				})
			})
		}, 900, 480)
		tt.SetScale(2)
		tt.Frame()
		// Hover "sparkle" in Light picker so both Hover ring and Selected ring appear
		_ = tt.Hover("头像 闪星")
		tt.Frame()
		saveTesterPNG(t, tt, outDir, "04_size_ladder_and_picker.png")
	})

	// 5. 05_perspective_3x3_morphing.png: Single-shape 3x3 (center + 8 directions at ±20°) true 3D perspective morphing
	t.Run("05_perspective_3x3_morphing", func(t *testing.T) {
		ResetBotAvatar3DCache()
		dirs := [3][3]struct {
			label  string
			gx, gy float32
		}{
			{{"↖ Up-Left", -0.85, -0.85}, {"↑ Up", 0, -1.0}, {"↗ Up-Right", 0.85, -0.85}},
			{{"← Left", -1.0, 0}, {"• Center (0°,0°)", 0, 0}, {"→ Right", 1.0, 0}},
			{{"↙ Down-Left", -0.85, 0.85}, {"↓ Down", 0, 1.0}, {"↘ Down-Right", 0.85, 0.85}},
		}
		renderGrid := func(title, shapeID, colorID string, dark bool) {
			bg := s.Hex("#FFFFFF")
			fg := s.Hex("#171717")
			sub := s.Hex("#737373")
			if dark {
				bg = s.Hex("#141414")
				fg = s.Hex("#F2F2F2")
				sub = s.Hex("#999999")
			}
			ui.Column().Style(s.Width(390), s.Padding(16, 18), s.Gap(10), s.Radius(16), s.Background(bg)).Children(func() {
				ui.Text(title).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(fg))
				for r := 0; r < 3; r++ {
					row := r
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
						for c := 0; c < 3; c++ {
							cell := dirs[row][c]
							ui.Column().Style(s.Width(108), s.Align(s.Center), s.Gap(4)).Children(func() {
								box := ui.Box().Style(s.Size(88))
								box.Draw(func(p *ui.Painter, rect ui.Rect) {
									pose := defaultBot3DPose(shapeID, colorID, dark, 84, 88)
									pose.GazeX = cell.gx
									pose.GazeY = cell.gy
									pose.YawDeg = cell.gx * 20.0
									pose.PitchDeg = -cell.gy * 20.0
									pose.DynRollDeg = cell.gx * 4.0
									vals := botAvatar3DShader.NewValues()
									drawBot3DLive(p, rect, vals, pose)
								})
								ui.Text(cell.label).Style(s.FontSize(10.5), s.TextColor(sub), s.SingleLine(true))
							})
						}
					})
				}
			})
		}

		tt := ui.NewTester(func() {
			ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(18), s.Gap(16), s.Background(s.Hex("#ECECEC"))).Children(func() {
				renderGrid("3×3 True 3D Perspective (square · sky · Light)", "square", "sky", false)
				renderGrid("3×3 True 3D Perspective (clover · graphite · Dark)", "clover", "graphite", true)
			})
		}, 832, 420)
		tt.SetScale(2)
		tt.Frame()
		saveTesterPNG(t, tt, outDir, "05_perspective_3x3_morphing.png")
	})

	// 6. 06_workspace_centering_light_dark.png: Real Sidebar + Chat Empty 64px Hero + Inspector 64px Hero + 332px Popover
	for _, theme := range []struct {
		name string
		dark bool
		file string
	}{
		{"light", false, "06_workspace_centering_light.png"},
		{"dark", true, "07_workspace_centering_dark.png"},
	} {
		tc := theme
		t.Run(tc.name, func(t *testing.T) {
			ResetBotAvatar3DCache()
			app := model.NewAppState(nil, nil, nil)
			app.SetDispatch(func(fn func()) { fn() })
			bots := []protocol.BotDTO{
				{ID: "b-fairy", Name: "Fairy", AvatarIcon: "clover", AvatarColor: "graphite", IsPinned: true, PinnedOrder: 0},
				{ID: "b-code", Name: "代码助手", AvatarIcon: "square", AvatarColor: "sky", IsPinned: true, PinnedOrder: 1},
				{ID: "b-write", Name: "灵感写作", AvatarIcon: "flower", AvatarColor: "rose", IsPinned: true, PinnedOrder: 2},
				{ID: "b-read", Name: "深度阅读", AvatarIcon: "teardrop", AvatarColor: "emerald", LastMessagePreview: "已完成 PDF 摘要整理"},
				{ID: "b-data", Name: "数据分析", AvatarIcon: "hex", AvatarColor: "violet", LastMessagePreview: "图表已生成，点击查看"},
				{ID: "b-plan", Name: "行程管家", AvatarIcon: "cloud", AvatarColor: "amber", LastMessagePreview: "明天 09:30 有项目评审"},
			}
			app.Bots.Set(bots)
			app.SelectedBotID.Set("b-fairy")
			sh := NewShellUI(app)
			sh.App.SidebarWidth.Set(260)
			bindings := mainWindowChatBindings(sh)
			bindings.InspectorOpen.Set(true)
			bindings.InspectorTab.Set(InspectorTabMemory)
			botIDMemo := ui.NewMemo(func() string { return "b-fairy" })
			inspW := ui.NewMemo(func() float32 { return 340 })

			tt := ui.NewTester(func() {
				ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
					renderSidebar(sh)
					ui.Box().Style(s.Grow(1), s.MinWidth(0), s.Height(s.Fill)).Children(func() {
						renderChatTimeline(sh, bots[0], bindings)
					})
					renderInspectorForBot(sh, botIDMemo, bindings, inspW, false, false, ui.NewSignal(false))
				})
			}, 1100, 680)
			tt.SetScale(2)
			tt.SetDark(tc.dark)
			tt.SetReduceMotion(true)
			tt.Frame()
			// Hover the Inspector Hero button so its 66x66 rounded selection border is visible around the centered 64x64 avatar!
			_ = tt.Hover("更换头像与颜色")
			tt.Frame()
			saveTesterPNG(t, tt, outDir, tc.file)
		})
	}

	// 7. 08_inspector_popover_and_new_bot_dialog.png: Real Inspector 332px Popover + New Bot 96px Dialog
	t.Run("08_inspector_popover_light", func(t *testing.T) {
		ResetBotAvatar3DCache()
		app := model.NewAppState(nil, nil, nil)
		app.SetDispatch(func(fn func()) { fn() })
		bot := protocol.BotDTO{ID: "b-pop", Name: "代码助手", AvatarIcon: "square", AvatarColor: "sky"}
		app.Bots.Set([]protocol.BotDTO{bot})
		sh := NewShellUI(app)
		bindings := mainWindowChatBindings(sh)
		bindings.InspectorOpen.Set(true)
		bindings.InspectorTab.Set(InspectorTabMemory)
		botIDMemo := ui.NewMemo(func() string { return bot.ID })
		inspW := ui.NewMemo(func() float32 { return 340 })

		tt := ui.NewTester(func() {
			ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Justify(s.End)).Children(func() {
				renderInspectorForBot(sh, botIDMemo, bindings, inspW, false, false, ui.NewSignal(false))
			})
		}, 420, 460)
		tt.SetScale(2)
		tt.SetReduceMotion(true)
		tt.Frame()
		_ = tt.Click("更换头像与颜色")
		tt.Frame()
		saveTesterPNG(t, tt, outDir, "08_inspector_popover_light.png")
	})

	t.Run("09_new_bot_dialog_light_dark", func(t *testing.T) {
		for _, tc := range []struct {
			dark bool
			file string
		}{
			{false, "09_new_bot_dialog_light.png"},
			{true, "10_new_bot_dialog_dark.png"},
		} {
			ResetBotAvatar3DCache()
			app := model.NewAppState(nil, nil, nil)
			app.SetDispatch(func(fn func()) { fn() })
			sh := NewShellUI(app)
			sh.NewBotDialogOpen.Set(true)
			tt := ui.NewTester(func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
					renderNewBotDialog(sh)
				})
			}, 540, 620)
			tt.SetScale(2)
			tt.SetDark(tc.dark)
			tt.SetReduceMotion(true)
			tt.Frame()
			_ = tt.Click("头像 四叶草")
			_ = tt.Click("颜色 晴空蓝")
			tt.Frame()
			saveTesterPNG(t, tt, outDir, tc.file)
		}
	})
}

// TestGenerateV2172VisualVerifySheet renders the single V2.17.2 verification sheet (14 shapes 2x7 LookUpRight
// + large tablet Center vs LookUpRight vs LookUpLeft comparison) when FAIRY_V2172_VERIFY_PATH is set.
func TestGenerateV2172VisualVerifySheet(t *testing.T) {
	outPath := os.Getenv("FAIRY_V2172_VERIFY_PATH")
	if outPath == "" {
		t.Skip("set FAIRY_V2172_VERIFY_PATH to render V2.17.2 visual verification PNG")
	}
	ResetBotAvatar3DCache()

	tt := ui.NewTester(func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Padding(20),
			s.Gap(16),
			s.Background(s.Hex("#ECECEC")),
		).Children(func() {
			// Top Panel: Tablet large comparison (Center vs LookUpRight vs LookUpLeft)
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(18, 22),
				s.Gap(14),
				s.Radius(16),
				s.Background(s.Hex("#FFFFFF")),
				s.BorderWidth(1),
				s.BorderColor(s.RGBA(0, 0, 0, 0.08)),
			).Children(func() {
				ui.Text("Fairy V2.17.2 — Tablet Large Comparison (Center · LookUpRight · LookUpLeft · Rose #F93498 · 120px @2x)").
					Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Hex("#171717")))
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceAround), s.Align(s.Center)).Children(func() {
					variants := []struct {
						title string
						sub   string
						pose  bot3DPose
					}{
						{
							title: "Center (RestPoseCenter)",
							sub:   "RestRoll -15° · Δθ_persp = 0°",
							pose:  staticPoseForMood("tablet", "rose", false, 112, 120, BotMoodIdle, 0, RestPoseCenter),
						},
						{
							title: "LookUpRight (Sidebar Default)",
							sub:   "yaw +25°, pitch +25° · eye ≈ -26.2°",
							pose:  staticPoseForMood("tablet", "rose", false, 112, 120, BotMoodIdle, 0, RestPoseLookUpRight),
						},
						{
							title: "LookUpLeft (Hover Mirror)",
							sub:   "yaw -25°, pitch +25° · shear flips +11.2°",
							pose: func() bot3DPose {
								p := defaultBot3DPose("tablet", "rose", false, 112, 120)
								p.GazeX = -restLookUpRightGazeX
								p.GazeY = restLookUpRightGazeY
								p.YawDeg = -restLookUpRightYawDeg
								p.PitchDeg = restLookUpRightPitchDeg
								return p
							}(),
						},
					}
					for _, v := range variants {
						item := v
						ui.Column().Style(s.Width(220), s.Align(s.Center), s.Gap(6)).Children(func() {
							box := ui.Box().Style(s.Size(120))
							box.Draw(func(p *ui.Painter, r ui.Rect) {
								vals := botAvatar3DShader.NewValues()
								drawBot3DLive(p, r, vals, item.pose)
							})
							ui.Text(item.title).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Hex("#171717")), s.SingleLine(true))
							ui.Text(item.sub).Style(s.FontSize(10.5), s.TextColor(s.Hex("#666666")), s.SingleLine(true))
						})
					}
				})
			})

			// Bottom Panel: All 14 Shapes in 2x7 Grid at LookUpRight
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(18, 22),
				s.Gap(14),
				s.Radius(16),
				s.Background(s.Hex("#FFFFFF")),
				s.BorderWidth(1),
				s.BorderColor(s.RGBA(0, 0, 0, 0.08)),
			).Children(func() {
				ui.Text("Fairy V2.17.2 — All 14 Shapes 2×7 LookUpRight Grid (Unified CCW RestRoll + Local Eyes + SDF Anti-Clip · 68px @2x)").
					Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Hex("#171717")))
				for row := 0; row < 2; row++ {
					rIdx := row
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
						for col := 0; col < 7; col++ {
							sh := bot3DShapePresets[rIdx*7+col]
							cID := botColorPresets[(rIdx*7+col+1)%len(botColorPresets)].ID
							if sh.ID == "clover" {
								cID = "graphite"
							} else if sh.ID == "tablet" {
								cID = "rose"
							}
							item := sh
							colorID := cID
							ui.Column().Style(s.Width(98), s.Align(s.Center), s.Gap(5)).Children(func() {
								box := ui.Box().Style(s.Size(72))
								box.Draw(func(p *ui.Painter, r ui.Rect) {
									pose := staticPoseForMood(item.ID, colorID, false, 68, 72, BotMoodIdle, 0, RestPoseLookUpRight)
									vals := botAvatar3DShader.NewValues()
									drawBot3DLive(p, r, vals, pose)
								})
								ui.Text(item.DisplayName()+" ("+item.ID+")").Style(s.FontSize(11), s.TextColor(s.Hex("#555555")), s.SingleLine(true))
							})
						}
					})
				}
			})
		})
	}, 840, 560)
	tt.SetScale(2)
	tt.Frame()
	saveTesterPNG(t, tt, filepath.Dir(outPath), filepath.Base(outPath))
}
