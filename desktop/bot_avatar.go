package main

import (
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// BotAvatarScene classifies where a Bot avatar is rendered so future V2.17
// illustration/raster/3D renderers can adapt detail level or framing per surface
// without changing call sites.
type BotAvatarScene uint8

const (
	AvatarSceneGeneric BotAvatarScene = iota
	AvatarSceneSidebarRow
	AvatarSceneSidebarPinned
	AvatarSceneSidebarCompact
	AvatarSceneChatHeader
	AvatarSceneChatEmpty
	AvatarSceneChatShimmer
	AvatarSceneInspectorHero
	AvatarSceneModal
	AvatarScenePalette
	AvatarSceneQuickChat
	AvatarSceneDragGhost
)

// BotAvatarProps describes a decoupled Bot avatar slot (V2.16 contract + V2.17 Live 3D engine).
// The outer slot is strictly a pure square Size(BoxSize) container with NO Overflow(Clip)
// and NO forced rounded background so volumetric 3D avatars and custom renderers draw without clipping.
type BotAvatarProps struct {
	BotID         string
	IconID        string
	ColorID       string
	BoxSize       float32
	IconSize      float32
	Scene         BotAvatarScene
	ReactiveIcon  func() string
	ReactiveColor func() string
	IsWorking     func() bool
	IsHovered     func() bool

	// V2.17 Live 3D rendering options consumed by the default volumetric 3D renderer.
	Shell         *ShellUI
	GetDipSize    func() float32
	CanvasSize    float32
	Gaze          *botAvatarGazeHandle
	MaxFPS        float32
	EntrancePop   bool
	ForceMood     *BotAvatarMood
	WindowFocused *ui.Signal[bool]
	StaticOnly    bool
}

// BotAvatarRenderer renders a Bot avatar into the current MyGo UI tree.
// Pluggable for V2.17 volumetric 3D / custom / test renderers.
type BotAvatarRenderer interface {
	Render(props BotAvatarProps) ui.Element
}

type volumetric3DBotAvatarRenderer struct{}

func (volumetric3DBotAvatarRenderer) Render(props BotAvatarProps) ui.Element {
	boxSize := props.BoxSize
	if boxSize <= 0 {
		boxSize = props.IconSize
	}
	if boxSize <= 0 {
		boxSize = 24
	}

	isLive := !props.StaticOnly && (props.Shell != nil || props.Gaze != nil || props.GetDipSize != nil || props.MaxFPS > 0 || props.EntrancePop || props.ForceMood != nil || props.CanvasSize > 0)
	if isLive {
		getIcon := props.ReactiveIcon
		if getIcon == nil {
			staticIcon := props.IconID
			getIcon = func() string { return staticIcon }
		}
		getColor := props.ReactiveColor
		if getColor == nil {
			staticColor := props.ColorID
			getColor = func() string { return staticColor }
		}
		return renderBotAvatarLive(botAvatarLiveOpts{
			Shell:         props.Shell,
			BotID:         props.BotID,
			Scene:         props.Scene,
			GetIcon:       getIcon,
			GetColor:      getColor,
			DipSize:       boxSize,
			GetDipSize:    props.GetDipSize,
			CanvasSize:    props.CanvasSize,
			Gaze:          props.Gaze,
			MaxFPS:        props.MaxFPS,
			EntrancePop:   props.EntrancePop,
			ForceMood:     props.ForceMood,
			WindowFocused: props.WindowFocused,
			StaticOnly:    props.StaticOnly,
		})
	}

	restProfile := restProfileForScene(props.Scene)

	if props.ReactiveIcon != nil || props.ReactiveColor != nil {
		getIcon := props.ReactiveIcon
		if getIcon == nil {
			staticIcon := props.IconID
			getIcon = func() string { return staticIcon }
		}
		getColor := props.ReactiveColor
		if getColor == nil {
			staticColor := props.ColorID
			getColor = func() string { return staticColor }
		}
		return renderBot3DStaticCanvasWithProfile(getIcon, getColor, boxSize, restProfile)
	}

	return renderBot3DStaticFixedWithProfile(props.IconID, props.ColorID, boxSize, restProfile)
}

type svgSceneSymbolAvatarRenderer struct{}

func (svgSceneSymbolAvatarRenderer) Render(props BotAvatarProps) ui.Element {
	boxSize := props.BoxSize
	if boxSize <= 0 {
		boxSize = props.IconSize
	}
	iconSize := props.IconSize
	if iconSize <= 0 {
		iconSize = boxSize
	}

	if props.ReactiveIcon != nil || props.ReactiveColor != nil {
		getIcon := props.ReactiveIcon
		if getIcon == nil {
			staticIcon := props.IconID
			getIcon = func() string { return staticIcon }
		}
		getColor := props.ReactiveColor
		if getColor == nil {
			staticColor := props.ColorID
			getColor = func() string { return staticColor }
		}
		return ui.Box().Style(
			s.Size(boxSize),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).Children(func() {
			ui.Icon(func() *ui.SVG {
				return sceneSymbolSVG(getIcon())
			}).Style(
				s.Size(iconSize),
				s.NoShrink(true),
				s.Dynamic(func() s.Attr {
					return s.TextColor(botIconColorForID(getColor()))
				}),
			)
		})
	}

	return ui.Box().Style(
		s.Size(boxSize),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		ui.Icon(sceneSymbolSVG(props.IconID)).Style(
			s.Size(iconSize),
			s.TextColor(botIconColorForID(props.ColorID)),
			s.NoShrink(true),
		)
	})
}

var (
	botAvatarRendererMu      sync.RWMutex
	defaultBotAvatarRenderer BotAvatarRenderer = volumetric3DBotAvatarRenderer{}
)

// setBotAvatarRenderer installs a custom BotAvatarRenderer (V2.17 / test injection hook)
// and returns a race-safe restore callback.
func setBotAvatarRenderer(r BotAvatarRenderer) (restore func()) {
	botAvatarRendererMu.Lock()
	prev := defaultBotAvatarRenderer
	if r == nil {
		defaultBotAvatarRenderer = volumetric3DBotAvatarRenderer{}
	} else {
		defaultBotAvatarRenderer = r
	}
	botAvatarRendererMu.Unlock()
	return func() {
		botAvatarRendererMu.Lock()
		defaultBotAvatarRenderer = prev
		botAvatarRendererMu.Unlock()
	}
}

// renderBotAvatarView renders a Bot avatar through the active BotAvatarRenderer.
func renderBotAvatarView(props BotAvatarProps) ui.Element {
	botAvatarRendererMu.RLock()
	renderer := defaultBotAvatarRenderer
	botAvatarRendererMu.RUnlock()
	if renderer == nil {
		renderer = volumetric3DBotAvatarRenderer{}
	}
	return renderer.Render(props)
}

// renderBotAvatar renders a pure-path Style B scene-symbol SVG avatar tinted with the bot's dual-mode preset color.
func renderBotAvatar(iconID, colorID string, boxSize, iconSize float32) ui.Element {
	return renderBotAvatarView(BotAvatarProps{
		IconID:   iconID,
		ColorID:  colorID,
		BoxSize:  boxSize,
		IconSize: iconSize,
		Scene:    AvatarSceneGeneric,
	})
}

// renderBotAvatarDynamic reactively updates a Bot's scene-symbol SVG and dual-mode tint in place with zero rebuilds.
func renderBotAvatarDynamic(getIcon func() string, getColor func() string, boxSize, iconSize float32) ui.Element {
	return renderBotAvatarView(BotAvatarProps{
		BoxSize:       boxSize,
		IconSize:      iconSize,
		Scene:         AvatarSceneGeneric,
		ReactiveIcon:  getIcon,
		ReactiveColor: getColor,
	})
}
