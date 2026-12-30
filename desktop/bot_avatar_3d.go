package main

import (
	"container/list"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"github.com/eloxt/fairy/shared/protocol"
)

// BotAvatarMood identifies the 5-state (+ Idle) visual expression mood of a 3D Bot avatar.
type BotAvatarMood uint8

const (
	BotMoodIdle        BotAvatarMood = 0
	BotMoodThinking    BotAvatarMood = 1
	BotMoodWorking     BotAvatarMood = 2
	BotMoodWaitingUser BotAvatarMood = 3
	BotMoodCompleted   BotAvatarMood = 4
	BotMoodError       BotAvatarMood = 5
)

// BotAvatarRestProfile selects the resting gaze baseline for a 3D Bot avatar surface (V2.17.2).
type BotAvatarRestProfile uint8

const (
	RestPoseCenter      BotAvatarRestProfile = 0
	RestPoseLookUpRight BotAvatarRestProfile = 1
)

const (
	bot3DMaxYawDeg          float32 = 25.0
	bot3DMaxPitchDeg        float32 = 25.0
	restLookUpRightGazeX    float32 = 0.60
	restLookUpRightGazeY    float32 = -0.56
	restLookUpRightYawDeg   float32 = 25.0
	restLookUpRightPitchDeg float32 = 25.0
)

func bot3DRestPoseParams(profile BotAvatarRestProfile) (gazeX, gazeY, yawDeg, pitchDeg float32) {
	if profile == RestPoseLookUpRight {
		return restLookUpRightGazeX, restLookUpRightGazeY, restLookUpRightYawDeg, restLookUpRightPitchDeg
	}
	return 0, 0, 0, 0
}

func restProfileForScene(scene BotAvatarScene) BotAvatarRestProfile {
	switch scene {
	case AvatarSceneSidebarRow, AvatarSceneSidebarPinned, AvatarSceneSidebarCompact:
		return RestPoseLookUpRight
	default:
		return RestPoseCenter
	}
}

// bot3DShapePreset defines one of the 14 V2.17.2 volumetric 3D Bot avatar shapes.
type bot3DShapePreset struct {
	Index          int32
	ID             string
	NameKey        string
	RestRoll       float32 // static resting CCW Z-roll in degrees (local-space eyes follow totalRoll)
	EyeOffsetX     float32 // local-space normalized eye anchor offset X (fraction of D)
	EyeOffsetY     float32 // local-space normalized eye anchor offset Y (fraction of D)
	EyeShearFactor float32 // multiplier for 3D gaze perspective shear (1.0 default; wedge >1 for steep facet)
}

func (p bot3DShapePreset) DisplayName() string {
	return tUI(p.NameKey)
}

// bot3DShapePresets matches protocol.ValidBotAvatarIcons in exact 2x7 picker order (V2.17.2 §3.1).
var bot3DShapePresets = []bot3DShapePreset{
	{Index: 0, ID: "blob", NameKey: "avatar.shape.blob", RestRoll: -22, EyeOffsetX: 0, EyeOffsetY: 0, EyeShearFactor: 1.0},
	{Index: 1, ID: "cloud", NameKey: "avatar.shape.cloud", RestRoll: -15, EyeOffsetX: 0, EyeOffsetY: 0.05, EyeShearFactor: 1.0},
	{Index: 2, ID: "square", NameKey: "avatar.shape.square", RestRoll: -16, EyeOffsetX: 0, EyeOffsetY: 0, EyeShearFactor: 1.0},
	{Index: 3, ID: "sparkle", NameKey: "avatar.shape.sparkle", RestRoll: -15, EyeOffsetX: 0, EyeOffsetY: 0, EyeShearFactor: 1.0},
	{Index: 4, ID: "clover", NameKey: "avatar.shape.clover", RestRoll: -15, EyeOffsetX: 0, EyeOffsetY: 0, EyeShearFactor: 1.0},
	{Index: 5, ID: "heart", NameKey: "avatar.shape.heart", RestRoll: -15, EyeOffsetX: 0, EyeOffsetY: -0.02, EyeShearFactor: 1.0},
	{Index: 6, ID: "flower", NameKey: "avatar.shape.flower", RestRoll: -15, EyeOffsetX: 0, EyeOffsetY: 0, EyeShearFactor: 1.0},
	{Index: 7, ID: "teardrop", NameKey: "avatar.shape.teardrop", RestRoll: -15, EyeOffsetX: 0, EyeOffsetY: 0.06, EyeShearFactor: 1.0},
	{Index: 8, ID: "tablet", NameKey: "avatar.shape.tablet", RestRoll: -15, EyeOffsetX: 0, EyeOffsetY: 0, EyeShearFactor: 1.0},
	{Index: 9, ID: "wedge", NameKey: "avatar.shape.wedge", RestRoll: -15, EyeOffsetX: -0.02, EyeOffsetY: 0.05, EyeShearFactor: 1.55},
	{Index: 10, ID: "house", NameKey: "avatar.shape.house", RestRoll: -15, EyeOffsetX: 0, EyeOffsetY: 0.05, EyeShearFactor: 1.0},
	{Index: 11, ID: "star", NameKey: "avatar.shape.star", RestRoll: -16, EyeOffsetX: 0, EyeOffsetY: 0, EyeShearFactor: 1.0},
	{Index: 12, ID: "hex", NameKey: "avatar.shape.hex", RestRoll: -15, EyeOffsetX: 0, EyeOffsetY: 0, EyeShearFactor: 1.0},
	{Index: 13, ID: "gem", NameKey: "avatar.shape.gem", RestRoll: -20, EyeOffsetX: 0, EyeOffsetY: 0.01, EyeShearFactor: 1.0},
}

var bot3DShapePresetMap = func() map[string]bot3DShapePreset {
	m := make(map[string]bot3DShapePreset, len(bot3DShapePresets))
	for _, p := range bot3DShapePresets {
		m[p.ID] = p
	}
	return m
}()

func lookupBot3DShape(iconID string) bot3DShapePreset {
	norm := protocol.NormalizeBotAvatarIcon(iconID)
	if p, ok := bot3DShapePresetMap[norm]; ok {
		return p
	}
	return bot3DShapePresetMap[protocol.DefaultBotAvatarIcon]
}

// bot3DMaterialColors holds the V5.10 (V2.17.1) flat solid fill + crisp eye colors for one theme mode.
type bot3DMaterialColors struct {
	Front    s.Color
	FrontHex string
	Eye      s.Color
	EyeHex   string
}

type bot3DPaletteEntry struct {
	ID    string
	Light bot3DMaterialColors
	Dark  bot3DMaterialColors
}

// bot3DPalette is the single source of truth for BOTH 3D Bot avatar flat solid body fills
// and the 11 color picker swatch dots (1:1 exact match per V2.17.1 PRD §3.2 & V5.10 §一.4).
// Graphite flips cleanly from pure #000000 (white eyes) in Light to pure #FFFFFF (#181818 eyes) in Dark.
// All other 10 vivid hues use pure #FFFFFF eyes in both Light and Dark themes.
// User chat bubbles (desktop/theme.go) remain on their independent V5.5 WCAG AA channel.
var bot3DPalette = map[string]bot3DPaletteEntry{
	"graphite": {
		ID:    "graphite",
		Light: bot3DMaterialColors{Front: s.Hex("#000000"), FrontHex: "#000000", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#FFFFFF"), FrontHex: "#FFFFFF", Eye: s.Hex("#181818"), EyeHex: "#181818"},
	},
	"caramel": {
		ID:    "caramel",
		Light: bot3DMaterialColors{Front: s.Hex("#A06B39"), FrontHex: "#A06B39", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#A16B39"), FrontHex: "#A16B39", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
	},
	"coral": {
		ID:    "coral",
		Light: bot3DMaterialColors{Front: s.Hex("#FB2B3E"), FrontHex: "#FB2B3E", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#FC2C3E"), FrontHex: "#FC2C3E", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
	},
	"orange": {
		ID:    "orange",
		Light: bot3DMaterialColors{Front: s.Hex("#FD690F"), FrontHex: "#FD690F", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#F9670E"), FrontHex: "#F9670E", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
	},
	"amber": {
		ID:    "amber",
		Light: bot3DMaterialColors{Front: s.Hex("#F59312"), FrontHex: "#F59312", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#F69412"), FrontHex: "#F69412", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
	},
	"emerald": {
		ID:    "emerald",
		Light: bot3DMaterialColors{Front: s.Hex("#14C16F"), FrontHex: "#14C16F", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#14C370"), FrontHex: "#14C370", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
	},
	"teal": {
		ID:    "teal",
		Light: bot3DMaterialColors{Front: s.Hex("#13B7A2"), FrontHex: "#13B7A2", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#13B8A3"), FrontHex: "#13B8A3", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
	},
	"sky": {
		ID:    "sky",
		Light: bot3DMaterialColors{Front: s.Hex("#1E86FC"), FrontHex: "#1E86FC", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#1884FC"), FrontHex: "#1884FC", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
	},
	"violet": {
		ID:    "violet",
		Light: bot3DMaterialColors{Front: s.Hex("#8F59F9"), FrontHex: "#8F59F9", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#905AFB"), FrontHex: "#905AFB", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
	},
	"rose": {
		ID:    "rose",
		Light: bot3DMaterialColors{Front: s.Hex("#F93498"), FrontHex: "#F93498", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#FB3499"), FrontHex: "#FB3499", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
	},
	"slate": {
		ID:    "slate",
		Light: bot3DMaterialColors{Front: s.Hex("#959595"), FrontHex: "#959595", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
		Dark:  bot3DMaterialColors{Front: s.Hex("#959595"), FrontHex: "#959595", Eye: s.Hex("#FFFFFF"), EyeHex: "#FFFFFF"},
	},
}

func lookupBot3DMaterial(colorID string, dark bool) bot3DMaterialColors {
	norm := protocol.NormalizeBotAvatarColor(colorID)
	entry, ok := bot3DPalette[norm]
	if !ok {
		entry = bot3DPalette[protocol.DefaultBotAvatarColor]
	}
	if dark {
		return entry.Dark
	}
	return entry.Light
}

// bot3DBodyColorForID returns the Light/Dark dual-mode 3D avatar flat solid color directly from bot3DPalette
// so 3D appearance picker swatch dots match the 3D avatar body 1:1 with zero drift.
func bot3DBodyColorForID(colorID string) s.Color {
	norm := protocol.NormalizeBotAvatarColor(colorID)
	entry, ok := bot3DPalette[norm]
	if !ok {
		entry = bot3DPalette[protocol.DefaultBotAvatarColor]
	}
	return s.LightDark(entry.Light.Front, entry.Dark.Front)
}

// botAvatar3DKage renders all 14 V2.17.1 / V5.10 flat-solid 3D Bot shapes with:
//   - 100% uniform flat FrontCol fill inside the body (zero Half-Lambert lighting, zero highlights,
//     zero darkened side walls, zero crease AO, zero static resting offset)
//   - True 3D pinhole perspective foreshortening (near-larger / far-smaller trapezoidal warp, k_persp = 0.26)
//   - Same-color Z-axis rounded volume envelope union (5-tap sweep along (-sin(yaw), sin(pitch)), 0 at rest)
//   - Convex front-surface dual vertical pill eyes with curved 3D gaze lead, X/Y perspective foreshortening,
//     <=24px legibility guard, and 5-state expression modes (neutral/blink, ^ ^ smile, half-lid)
//   - Optional SDF-following outer contour ring for picker hover/selected states
//
// Output is premultiplied RGBA as required by MyGo Kage shaders.
const botAvatar3DKage = `package main

var Shape float
var RestRoll float
var EyeShear float  // per-shape multiplier for 3D gaze perspective shear (1.0 default, >1 for wedge facet)
var BodyPose vec4   // x: yaw(rad), y: pitch(rad), z: dynamicRoll(rad), w: shapeScale
var BodyXform vec4  // x: scaleX, y: scaleY, z: floatY(uv), w: dipSize
var EyeAnchor vec4  // x: offsetX(frac D), y: offsetY(frac D), z: gazeX(-1..1), w: gazeY(-1..1)
var EyeParams vec4  // x: eyeOpen(0..1.2), y: eyeScaleW, z: eyeScaleH, w: eyeMode(0=pill,1=smile,2=halflid)
var RingParams vec4 // x: ringAlpha, y: ringGapUV, z: ringStrokeUV, w: canvasDip
var FrontCol vec4
var EyeCol vec4
var RingCol vec4

func rot2(p vec2, a float) vec2 {
	c := cos(a)
	s := sin(a)
	return vec2(c*p.x-s*p.y, s*p.x+c*p.y)
}

func smin(a, b, k float) float {
	h := clamp(0.5+0.5*(b-a)/k, 0.0, 1.0)
	return mix(b, a, h) - k*h*(1.0-h)
}

func smax(a, b, k float) float {
	return -smin(-a, -b, k)
}

func sdCircle(p vec2, r float) float {
	return length(p) - r
}

func sdBox(p, b vec2, r float) float {
	q := abs(p) - b
	return length(max(q, 0.0)) + min(max(q.x, q.y), 0.0) - r
}

func sdSegment(p, a, b vec2) float {
	pa := p - a
	ba := b - a
	h := clamp(dot(pa, ba)/max(dot(ba, ba), 0.0001), 0.0, 1.0)
	return length(pa - ba*h)
}

func sdEqTriangle(p vec2, r float) float {
	k := 1.7320508
	p.x = abs(p.x) - r
	p.y = p.y + r/k
	if p.x+k*p.y > 0.0 {
		p = vec2(p.x-k*p.y, -k*p.x-p.y) / 2.0
	}
	p.x -= clamp(p.x, -2.0*r, 0.0)
	return -length(p) * sign(p.y)
}

func sdUnevenCapsule(p vec2, r1, r2, h float) float {
	p.x = abs(p.x)
	b := (r1 - r2) / h
	a := sqrt(max(0.0001, 1.0-b*b))
	k := dot(p, vec2(-b, a))
	if k < 0.0 {
		return length(p) - r1
	}
	if k > a*h {
		return length(p-vec2(0.0, h)) - r2
	}
	return dot(p, vec2(a, b)) - r1
}

func sdHexagon(p vec2, r float) float {
	q := abs(p)
	return max(dot(q, vec2(0.8660254, 0.5)), q.y) - r
}

func sdRhombus(p, b vec2) float {
	p = abs(p)
	ba := vec2(-b.x, b.y)
	pa := p - vec2(b.x, 0.0)
	h := clamp(dot(pa, ba)/max(dot(ba, ba), 0.0001), 0.0, 1.0)
	d := length(pa - ba*h)
	s := sign(p.x*b.y + p.y*b.x - b.x*b.y)
	return d * s
}

func sdHeartUnit(p vec2) float {
	// Plump marshmallow heart (screen y-down -> IQ heart space y-up), calibrated to rotated (-15°) bbox center
	r := p + vec2(-0.045, -0.057)
	u := vec2(abs(r.x)*0.84, 0.555-r.y*0.86)
	if u.y+u.x > 1.0 {
		return (sqrt(dot(u-vec2(0.25, 0.75), u-vec2(0.25, 0.75))) - 0.3535534) / 0.85 - 0.085
	}
	d1 := dot(u-vec2(0.0, 1.0), u-vec2(0.0, 1.0))
	t := max(u.x+u.y, 0.0) * 0.5
	d2 := dot(u-vec2(t, t), u-vec2(t, t))
	s := sign(u.x - u.y)
	return (sqrt(min(d1, d2))*s)/0.85 - 0.085
}

func sdHouseUnit(p vec2) float {
	// Symmetric pentagon calibrated to exact rotated (-15°) (0,0) bbox center
	r := p + vec2(0.012, 0.062)
	q := vec2(abs(r.x), r.y)
	e1 := sdSegment(q, vec2(0.0, -0.70), vec2(0.72, -0.08))
	e2 := sdSegment(q, vec2(0.72, -0.08), vec2(0.62, 0.66))
	e3 := sdSegment(q, vec2(0.62, 0.66), vec2(0.0, 0.66))
	d := min(min(e1, e2), e3)
	h1 := dot(q-vec2(0.0, -0.70), vec2(0.6527, -0.7576))
	h2 := dot(q-vec2(0.72, -0.08), vec2(0.9910, 0.1339))
	h3 := q.y - 0.66
	inside := max(max(h1, h2), h3)
	if inside < 0.0 {
		d = -d
	}
	return d - 0.15
}

func evalShapeSDF(p vec2, idx int) float {
	if idx == 0 {
		// 0: blob (plump 92x88 organic oval sphere, exact (0,0) centered origin)
		q := vec2(p.x/0.87, p.y/0.83)
		return (length(q) - 1.0) * 0.85
	}
	if idx == 1 {
		// 1: cloud (fluffy soft cloud, calibrated to exact rotated (-15°) bbox center)
		q := p + vec2(0.032, 0.014)
		dTop := sdCircle(q-vec2(0.0, -0.18), 0.50)
		dL := sdCircle(q-vec2(-0.46, 0.14), 0.40)
		dR := sdCircle(q-vec2(0.46, 0.14), 0.40)
		dBot := sdBox(q-vec2(0.0, 0.28), vec2(0.45, 0.14), 0.14)
		return smin(smin(dTop, smin(dL, dR, 0.16), 0.16), dBot, 0.12)
	}
	if idx == 2 {
		// 2: square (soft pillowy squircle)
		return sdBox(p, vec2(0.52, 0.52), 0.30)
	}
	if idx == 3 {
		// 3: sparkle (plump concave 4-point star)
		q := abs(p)
		dBase := sdCircle(p, 0.94)
		dCut := -sdCircle(q-vec2(0.86, 0.86), 0.72)
		return smax(dBase, dCut, 0.15)
	}
	if idx == 4 {
		// 4: clover (4-leaf plump clover - default Fairy)
		q := abs(p)
		dLobe := sdCircle(q-vec2(0.32, 0.32), 0.46)
		dCenter := sdCircle(p, 0.46)
		return smin(dLobe, dCenter, 0.14)
	}
	if idx == 5 {
		// 5: heart (plump rounded heart, bbox centered)
		return sdHeartUnit(p)
	}
	if idx == 6 {
		// 6: flower (6-petal plump blossom around full center disk)
		ang := atan2(p.y, p.x) + 1.5707963
		sector := 1.0471976 // 2*pi/6
		a := mod(ang+sector*0.5, sector) - sector*0.5
		r := length(p)
		fp := vec2(cos(a), sin(a)) * r
		dPetal := sdCircle(fp-vec2(0.45, 0.0), 0.37)
		dCenter := sdCircle(p, 0.50)
		return smin(dPetal, dCenter, 0.12)
	}
	if idx == 7 {
		// 7: teardrop (plump soft raindrop, tip at top, cozy belly at bottom, calibrated to rotated bbox center)
		q := p + vec2(0.043, 0.021)
		return sdUnevenCapsule(vec2(q.x, 0.18-q.y), 0.67, 0.17, 0.86)
	}
	if idx == 8 {
		// 8: tablet (~1.48:1 horizontal rounded pill)
		return sdBox(p, vec2(0.28, 0.0), 0.58)
	}
	if idx == 9 {
		// 9: wedge (plump onigiri rounded triangle, apex up, calibrated to rotated (-15°) bbox center)
		q := p + vec2(0.115, 0.117)
		return sdEqTriangle(vec2(q.x, -q.y+0.18), 0.62) - 0.24
	}
	if idx == 10 {
		// 10: house (cozy pitched-roof house, bbox centered)
		return sdHouseUnit(p)
	}
	if idx == 11 {
		// 11: star (6-point marshmallow soft star)
		dUp := sdEqTriangle(vec2(p.x, -p.y), 0.66) - 0.15
		dDn := sdEqTriangle(vec2(p.x, p.y), 0.66) - 0.15
		return smin(dUp, dDn, 0.12)
	}
	if idx == 12 {
		// 12: hex (soft rounded hexagon)
		return sdHexagon(p, 0.68) - 0.18
	}
	// 13: gem (plump rounded diamond)
	return sdRhombus(p, vec2(0.66, 0.76)) - 0.16
}

// shapeFieldPersp evaluates the 2D shape SDF under true 3D pinhole perspective projection:
// depth z(p) = p.x*sin(yaw) - p.y*sin(pitch), denom = clamp(1 - k_persp*z, 0.72, 1.32),
// creating genuine near-larger / far-smaller trapezoidal foreshortening on rotation.
func shapeFieldPersp(p vec2, idx int, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch float) float {
	const kPersp = 0.26
	z := p.x*sinYaw - p.y*sinPitch
	denom := clamp(1.0-kPersp*z, 0.72, 1.32)
	q := p / denom
	q.x /= max(cosYaw, 0.78)
	q.y /= max(cosPitch, 0.78)
	q.x /= max(sx, 0.5)
	q.y /= max(sy, 0.5)
	q = rot2(q, -totalRoll)
	invScale := 1.0 / max(scale, 0.01)
	return evalShapeSDF(q*invScale, idx) * scale * denom
}

func eyesMaxSignedDist(
	center vec2,
	halfGap, totalRoll, eyeAngle, rL, hL, rR, hR, safeMargin float,
	idx int,
	scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch float,
) float {
	pairDir := rot2(vec2(1.0, 0.0), totalRoll)
	eyeAxisY := rot2(vec2(0.0, 1.0), eyeAngle)
	cL := center - pairDir*halfGap
	cR := center + pairDir*halfGap

	d1 := shapeFieldPersp(cL-eyeAxisY*hL, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) + rL + safeMargin
	d2 := shapeFieldPersp(cL+eyeAxisY*hL, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) + rL + safeMargin
	d3 := shapeFieldPersp(cR-eyeAxisY*hR, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) + rR + safeMargin
	d4 := shapeFieldPersp(cR+eyeAxisY*hR, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) + rR + safeMargin
	return max(max(d1, d2), max(d3, d4))
}

func evalOneEye(p vec2, halfW, halfH, mode, side float) float {
	if mode > 0.5 && mode < 1.5 {
		// Mode 1: Completed happy '^ ^' curved smile arc (strictly separated left & right arches)
		span := min(halfW*1.16, halfH*0.56)
		thick := max(halfW*0.54, 0.016)
		px := clamp(p.x, -span, span)
		t := px / max(span, 0.001)
		arcY := (t*t - 0.38) * halfH * 0.72
		dL := sdSegment(p, vec2(-span, 0.62*halfH*0.72), vec2(-span*0.42, -0.20*halfH*0.72))
		dM := sdSegment(p, vec2(-span*0.42, -0.20*halfH*0.72), vec2(span*0.42, -0.20*halfH*0.72))
		dR := sdSegment(p, vec2(span*0.42, -0.20*halfH*0.72), vec2(span, 0.62*halfH*0.72))
		dArc := min(min(dL, dM), dR)
		dCurve := length(p - vec2(px, arcY))
		return min(dArc, dCurve) - thick
	}
	// Vertical pill capsule (handles blink gracefully when halfH < halfW)
	r := min(halfW, halfH)
	bx := max(halfW-r, 0.0)
	by := max(halfH-r, 0.0)
	dPill := sdBox(p, vec2(bx, by), r)
	if mode >= 1.5 {
		// Mode 2: Error gentle half-lid (~50% soft upper eyelid, slight empathetic droop)
		tilt := side * 0.14
		lidY := -halfH*0.02 + p.x*tilt
		dLid := lidY - p.y
		return smax(dPill, dLid, r*0.35)
	}
	return dPill
}

func Fragment(dst vec4, pos vec2) vec4 {
	rs := max(rectSize(), vec2(1.0, 1.0))
	pxSize := min(rs.x, rs.y) * max(pixelScale(), 1.0)
	aa := 2.0 / max(pxSize, 1.0)

	uv := (pos/rs - 0.5) * 2.0
	uv.y -= BodyXform.z // subtle floatY offset

	idx := int(Shape + 0.5)
	yaw := BodyPose.x
	pitch := BodyPose.y
	dynRoll := BodyPose.z
	scale := BodyPose.w
	sx := BodyXform.x
	sy := BodyXform.y
	dipSize := BodyXform.w
	totalRoll := RestRoll + dynRoll

	sinYaw := sin(yaw)
	cosYaw := cos(yaw)
	sinPitch := sin(pitch)
	cosPitch := cos(pitch)

	// Front face under true 3D perspective projection (exact 0 offset at rest)
	dFront := shapeFieldPersp(uv, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch)

	// Same-color Z-axis rounded volume envelope union (V2.17.2):
	// Zero offset at yaw=0, pitch=0; smoothly rounds out rear volume on head rotation without distorting silhouette axis.
	// Lossless early-out: interior pixels (dFront <= -aa*1.2) already have outerAlpha == 1.0, and far exterior pixels
	// (when no ring is drawn) cannot reach the AA band even at max extrude offset.
	extrude := vec2(-sinYaw, sinPitch) * (0.026 * scale)
	dOuter := dFront
	if dot(extrude, extrude) > 0.000001 && dFront > -aa*1.2 && (RingParams.x > 0.001 || dFront < 0.22*scale+aa*2.0) {
		for i := 1; i <= 3; i++ {
			t := float(i) / 3.0
			// Gentle 0.6% rounded rear bevel taper scaled proportionally to 0.026 Z extrusion
			bevelInset := (0.006 * scale) * t * t
			dt := shapeFieldPersp(uv-extrude*t, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) + bevelInset
			if dt < dOuter {
				dOuter = dt
			}
		}
	}

	outerAlpha := smoothstep(aa*1.10, -aa*1.10, dOuter)

	// --- Dual local-space vertical pill eyes with 3D spherical perspective shear & SDF anti-clip clamp (V2.17.2) ---
	eyeAlpha := 0.0
	if outerAlpha > 0.001 {
		dUV := 1.84 * scale
		canvasDip := max(RingParams.w, max(dipSize, 1.0))

		eyeW := 0.112 * dUV
		if dipSize <= 24.5 {
			minEyeWDip := max(2.0, 0.12*dipSize)
			eyeW = max(eyeW, (minEyeWDip/canvasDip)*2.0)
		}
		eyeH := 0.242 * dUV
		eyeGap := 0.236 * dUV

		gazeX := EyeAnchor.z
		gazeY := EyeAnchor.w

		halfGap := 0.5 * eyeGap * max(0.78, cosYaw)
		absGX := abs(gazeX)
		absGY := abs(gazeY)

		// X-axis near/far perspective foreshortening (near eye opens slightly, far eye compresses toward cheek)
		nearScaleX := max(0.90, cosYaw*(1.0+0.06*absGX))
		farScaleX := max(0.78, cosYaw*(1.0-0.14*absGX))
		leftScaleX := nearScaleX
		rightScaleX := farScaleX
		if gazeX < 0.0 {
			leftScaleX = farScaleX
			rightScaleX = nearScaleX
		}

		// Y-axis pitch perspective compression + subtle near/far vertical taper
		pitchScaleY := max(0.84, cosPitch*(1.0-0.08*absGY))
		nearScaleY := pitchScaleY * (1.0 + 0.03*absGX)
		farScaleY := pitchScaleY * (1.0 - 0.04*absGX)
		leftScaleY := nearScaleY
		rightScaleY := farScaleY
		if gazeX < 0.0 {
			leftScaleY = farScaleY
			rightScaleY = nearScaleY
		}

		eyeOpen := max(EyeParams.x, 0.05)
		eScaleW := EyeParams.y
		eScaleH := EyeParams.z
		eMode := EyeParams.w

		leftHalfW := 0.5 * eyeW * eScaleW * leftScaleX
		rightHalfW := 0.5 * eyeW * eScaleW * rightScaleX
		leftHalfH := 0.5 * eyeH * eScaleH * eyeOpen * leftScaleY
		rightHalfH := 0.5 * eyeH * eScaleH * eyeOpen * rightScaleY

		// 3D spherical gaze perspective shear angle: Δθ_persp = -atan(sin(yaw) * tan(pitchUp))
		// Final screen eye axis angle = totalRoll + Δθ_persp (pairLine stays strictly parallel to totalRoll).
		tanPitch := sinPitch / max(cosPitch, 0.25)
		shearFactor := max(EyeShear, 0.01)
		perspShear := -atan2(sinYaw*tanPitch, 1.0) * shearFactor
		eyeAngle := totalRoll + perspShear

		// Anchor offset lives in the shape's local coordinate system (rotates with totalRoll).
		localAnchor := vec2(EyeAnchor.x*sx, EyeAnchor.y*sy) * dUV
		screenAnchor := rot2(localAnchor, totalRoll)

		// Calibrated spherical front-surface gaze lead (tablet LookUpRight targets dx/D ≈ +0.145, dy/D ≈ -0.141).
		desiredLead := vec2(gazeX, gazeY) * (0.174 * dUV)

		// Lossless bounding-band early reject: eyePairCenter always lies on [screenAnchor, screenAnchor+desiredLead],
		// so fragments farther than eyeBoundR from that segment cannot touch either eye and skip the SDF clamp.
		eyeBoundR := halfGap + max(leftHalfH, rightHalfH) + max(leftHalfW, rightHalfW) + aa*2.5 + 0.02
		if sdSegment(uv, screenAnchor, screenAnchor+desiredLead) <= eyeBoundR {
			// Uniform-only SDF inner-contour safety clamp: ensures both eyes stay 100% inside the front body
			// silhouette across all 14 shapes and all 8 full-deflection gaze directions with zero distortion.
			safeT := 1.0
			if dot(desiredLead, desiredLead) > 0.000001 {
				rL := leftHalfW
				hL := max(leftHalfH-leftHalfW, 0.0)
				rR := rightHalfW
				hR := max(rightHalfH-rightHalfW, 0.0)
				safeMargin := 0.036 * dUV
				if eyesMaxSignedDist(screenAnchor+desiredLead, halfGap, totalRoll, eyeAngle, rL, hL, rR, hR, safeMargin, idx, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) > 0.0 {
					lo := 0.0
					hi := 1.0
					for i := 0; i < 6; i++ {
						mid := 0.5 * (lo + hi)
						if eyesMaxSignedDist(screenAnchor+desiredLead*mid, halfGap, totalRoll, eyeAngle, rL, hL, rR, hR, safeMargin, idx, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) <= 0.0 {
							lo = mid
						} else {
							hi = mid
						}
					}
					safeT = lo
				}
			}
			eyePairCenter := screenAnchor + desiredLead*safeT

			// Transform fragment UV into pair local frame rotated by totalRoll (pairLine == totalRoll),
			// then tilt each individual eye's vertical axis by perspShear around its own center.
			ePair := rot2(uv-eyePairCenter, -totalRoll)
			pL := rot2(ePair-vec2(-halfGap, 0.0), -perspShear)
			pR := rot2(ePair-vec2(halfGap, 0.0), -perspShear)

			dEyeL := evalOneEye(pL, leftHalfW, leftHalfH, eMode, -1.0)
			dEyeR := evalOneEye(pR, rightHalfW, rightHalfH, eMode, 1.0)
			dEyes := min(dEyeL, dEyeR)
			eyeAlpha = smoothstep(aa*1.05, -aa*1.05, dEyes) * outerAlpha
		}
	}

	// 100% pure uniform flat FrontCol fill + pure EyeCol eyes (zero lighting/gradient/dark rim)
	finalRGB := mix(FrontCol.rgb, EyeCol.rgb, eyeAlpha)
	finalAlpha := outerAlpha

	// Optional SDF-following outer contour ring for picker hover/selected state (V5.10 §五.1)
	if RingParams.x > 0.001 {
		ringGap := RingParams.y
		halfStroke := RingParams.z * 0.5
		dRing := abs(dOuter-(ringGap+halfStroke)) - halfStroke
		rAlpha := smoothstep(aa*1.1, -aa*1.1, dRing) * RingParams.x * (1.0 - outerAlpha)
		if rAlpha > 0.001 {
			outA := finalAlpha + rAlpha*(1.0-finalAlpha)
			if outA > 0.0001 {
				finalRGB = (finalRGB*finalAlpha + RingCol.rgb*rAlpha*(1.0-finalAlpha)) / outA
				finalAlpha = outA
			}
		}
	}

	return vec4(finalRGB*finalAlpha, finalAlpha)
}
`

var (
	botAvatar3DShader = shader.MustCompile(botAvatar3DKage)

	uBot3DShape      = botAvatar3DShader.Uniform("Shape")
	uBot3DRestRoll   = botAvatar3DShader.Uniform("RestRoll")
	uBot3DEyeShear   = botAvatar3DShader.Uniform("EyeShear")
	uBot3DBodyPose   = botAvatar3DShader.Uniform("BodyPose")
	uBot3DBodyXform  = botAvatar3DShader.Uniform("BodyXform")
	uBot3DEyeAnchor  = botAvatar3DShader.Uniform("EyeAnchor")
	uBot3DEyeParams  = botAvatar3DShader.Uniform("EyeParams")
	uBot3DRingParams = botAvatar3DShader.Uniform("RingParams")
	uBot3DFrontCol   = botAvatar3DShader.Uniform("FrontCol")
	uBot3DEyeCol     = botAvatar3DShader.Uniform("EyeCol")
	uBot3DRingCol    = botAvatar3DShader.Uniform("RingCol")
)

// bot3DPose holds all instantaneous per-frame parameters passed into the 3D Kage shader.
type bot3DPose struct {
	ShapeID    string
	ColorID    string
	Dark       bool
	DipSize    float32 // logical avatar visual slot DIP size (e.g. 20, 28, 32, 40, 64, 96)
	CanvasDip  float32 // logical canvas DIP size (== DipSize normally, > DipSize for picker ring or 116px hero overflow)
	YawDeg     float32 // head yaw in degrees (±20)
	PitchDeg   float32 // head pitch in degrees (±20)
	DynRollDeg float32 // dynamic Z-roll in degrees (mood tilt + hover roll)
	ScaleX     float32 // horizontal squash/stretch (default 1)
	ScaleY     float32 // vertical squash/stretch (default 1)
	FloatYDip  float32 // vertical floating offset in DIPs
	GazeX      float32 // eye gaze X (-1..1)
	GazeY      float32 // eye gaze Y (-1..1)
	EyeOpen    float32 // vertical eye openness (1.0 normal, 0.08 blink, 0.68 squint)
	EyeScaleW  float32 // eye width multiplier (1.0 normal, 1.12 waiting)
	EyeScaleH  float32 // eye height multiplier (1.0 normal, 1.05 working)
	EyeMode    float32 // 0=pill, 1=smile '^ ^', 2=half-lid
	RingState  uint8   // 0=none, 1=hover, 2=selected
}

func defaultBot3DPose(iconID, colorID string, dark bool, dipSize, canvasDip float32) bot3DPose {
	if canvasDip <= 0 {
		canvasDip = dipSize
	}
	return bot3DPose{
		ShapeID:   protocol.NormalizeBotAvatarIcon(iconID),
		ColorID:   protocol.NormalizeBotAvatarColor(colorID),
		Dark:      dark,
		DipSize:   dipSize,
		CanvasDip: canvasDip,
		ScaleX:    1,
		ScaleY:    1,
		EyeOpen:   1,
		EyeScaleW: 1,
		EyeScaleH: 1,
	}
}

// staticPoseForMood returns the clean resting / ReduceMotion static pose for each of the 5 states + Idle.
func staticPoseForMood(iconID, colorID string, dark bool, dipSize, canvasDip float32, mood BotAvatarMood, ringState uint8, restProfile BotAvatarRestProfile) bot3DPose {
	pose := defaultBot3DPose(iconID, colorID, dark, dipSize, canvasDip)
	pose.RingState = ringState
	switch mood {
	case BotMoodIdle:
		gx, gy, yaw, pitch := bot3DRestPoseParams(restProfile)
		pose.GazeX = gx
		pose.GazeY = gy
		pose.YawDeg = yaw
		pose.PitchDeg = pitch
	case BotMoodThinking:
		pose.EyeOpen = 0.68
		pose.GazeX = 0.28
		pose.GazeY = -0.32
		pose.PitchDeg = 3
	case BotMoodWorking:
		pose.EyeScaleH = 1.05
		pose.GazeX = 0.25
		pose.YawDeg = 5
	case BotMoodWaitingUser:
		pose.EyeScaleW = 1.12
		pose.EyeScaleH = 1.02
		pose.DynRollDeg = 9 // V5.10 §五.2: iconic +9° Z-axis head tilt
		pose.PitchDeg = 4
	case BotMoodCompleted:
		pose.EyeMode = 1 // ^ ^ happy smile arcs
	case BotMoodError:
		pose.EyeMode = 2 // gentle ~50% half-lid
	}
	return pose
}

func fillBot3DUniforms(vals *shader.Values, pose bot3DPose) {
	sh := lookupBot3DShape(pose.ShapeID)
	mat := lookupBot3DMaterial(pose.ColorID, pose.Dark)

	canvasDip := pose.CanvasDip
	if canvasDip <= 0 {
		canvasDip = pose.DipSize
	}
	if canvasDip <= 0 {
		canvasDip = 32
	}
	dipSize := pose.DipSize
	if dipSize <= 0 {
		dipSize = canvasDip
	}

	// Body fills ~83% of DipSize (leaving 8.5% transparent margin per side),
	// scaled into CanvasDip when the draw rect is larger (e.g. picker ring or hero overflow).
	shapeScale := float32(0.83) * (dipSize / canvasDip)
	if shapeScale > 0.90 {
		shapeScale = 0.90
	}

	const deg2rad = math.Pi / 180.0
	restRollRad := sh.RestRoll * deg2rad
	yawRad := pose.YawDeg * deg2rad
	pitchRad := pose.PitchDeg * deg2rad
	dynRollRad := pose.DynRollDeg * deg2rad

	sx := pose.ScaleX
	if sx <= 0 {
		sx = 1
	}
	sy := pose.ScaleY
	if sy <= 0 {
		sy = 1
	}
	floatYUV := (pose.FloatYDip / canvasDip) * 2.0

	eyeOpen := pose.EyeOpen
	if eyeOpen <= 0 {
		eyeOpen = 1
	}
	eyeW := pose.EyeScaleW
	if eyeW <= 0 {
		eyeW = 1
	}
	eyeH := pose.EyeScaleH
	if eyeH <= 0 {
		eyeH = 1
	}

	var ringAlpha, ringGapUV, ringStrokeUV float32
	ringCol := s.RGBA(0, 0, 0, 1)
	if pose.RingState > 0 {
		ringGapUV = (2.6 / canvasDip) * 2.0
		ringStrokeUV = (1.5 / canvasDip) * 2.0
		if pose.Dark {
			ringCol = s.Hex("#FFFFFF")
			if pose.RingState == 2 {
				ringAlpha = 0.36
			} else {
				ringAlpha = 0.16
			}
		} else {
			ringCol = s.Hex("#000000")
			if pose.RingState == 2 {
				ringAlpha = 0.30
			} else {
				ringAlpha = 0.14
			}
		}
	}

	eyeShear := sh.EyeShearFactor
	if eyeShear <= 0 {
		eyeShear = 1.0
	}

	vals.Float(uBot3DShape, float32(sh.Index)).
		Float(uBot3DRestRoll, restRollRad).
		Float(uBot3DEyeShear, eyeShear).
		Vec4(uBot3DBodyPose, yawRad, pitchRad, dynRollRad, shapeScale).
		Vec4(uBot3DBodyXform, sx, sy, floatYUV, dipSize).
		Vec4(uBot3DEyeAnchor, sh.EyeOffsetX, sh.EyeOffsetY, pose.GazeX, pose.GazeY).
		Vec4(uBot3DEyeParams, eyeOpen, eyeW, eyeH, pose.EyeMode).
		Vec4(uBot3DRingParams, ringAlpha, ringGapUV, ringStrokeUV, canvasDip).
		Color(uBot3DFrontCol, mat.Front).
		Color(uBot3DEyeCol, mat.Eye).
		Color(uBot3DRingCol, ringCol)
}

// --- Physical-Pixel LRU ui.Canvas Bitmap Cache (Tier 3 <=24px & resting/picker static bitmaps) ---

const bot3DCacheMaxEntries = 256

type bot3DCacheKey struct {
	shapeIdx     int32
	colorID      string
	dark         bool
	canvasPx     int
	dipSizeX10   int
	canvasDipX10 int
	mood         BotAvatarMood
	ringState    uint8
	restProfile  BotAvatarRestProfile
}

type bot3DCacheEntry struct {
	key    bot3DCacheKey
	canvas *ui.Canvas
	elem   *list.Element
}

type bot3DCanvasLRU struct {
	mu      sync.Mutex
	entries map[bot3DCacheKey]*bot3DCacheEntry
	order   *list.List
}

var (
	globalBot3DCache = &bot3DCanvasLRU{
		entries: make(map[bot3DCacheKey]*bot3DCacheEntry, bot3DCacheMaxEntries),
		order:   list.New(),
	}

	bot3DCacheHits       atomic.Int64
	bot3DCacheMisses     atomic.Int64
	bot3DLiveShaderDraws atomic.Int64
)

// ResetBotAvatar3DCache clears the static 3D avatar bitmap cache and telemetry counters (for tests).
func ResetBotAvatar3DCache() {
	globalBot3DCache.mu.Lock()
	globalBot3DCache.entries = make(map[bot3DCacheKey]*bot3DCacheEntry, bot3DCacheMaxEntries)
	globalBot3DCache.order.Init()
	globalBot3DCache.mu.Unlock()
	bot3DCacheHits.Store(0)
	bot3DCacheMisses.Store(0)
	bot3DLiveShaderDraws.Store(0)
	bot3DIdleTimersScheduled.Store(0)
	bot3DLastAnimFPS.Store(0)
}

func makeBot3DCacheKey(pose bot3DPose, mood BotAvatarMood, canvasPx int, restProfile BotAvatarRestProfile) bot3DCacheKey {
	if canvasPx < 1 {
		canvasPx = 1
	}
	sh := lookupBot3DShape(pose.ShapeID)
	return bot3DCacheKey{
		shapeIdx:     sh.Index,
		colorID:      protocol.NormalizeBotAvatarColor(pose.ColorID),
		dark:         pose.Dark,
		canvasPx:     canvasPx,
		dipSizeX10:   int(math.Round(float64(pose.DipSize * 10))),
		canvasDipX10: int(math.Round(float64(pose.CanvasDip * 10))),
		mood:         mood,
		ringState:    pose.RingState,
		restProfile:  restProfile,
	}
}

func (c *bot3DCanvasLRU) getOrDraw(p *ui.Painter, pose bot3DPose, mood BotAvatarMood, canvasPx int, restProfile BotAvatarRestProfile) *ui.Bitmap {
	if canvasPx < 1 {
		canvasPx = 1
	}
	key := makeBot3DCacheKey(pose, mood, canvasPx, restProfile)

	c.mu.Lock()
	if ent, ok := c.entries[key]; ok {
		c.order.MoveToFront(ent.elem)
		bmp := ent.canvas.Bitmap()
		c.mu.Unlock()
		bot3DCacheHits.Add(1)
		return bmp
	}
	c.mu.Unlock()

	// Cache miss: render once into an offscreen physical-pixel ui.Canvas.
	cv := ui.NewCanvas(canvasPx, canvasPx)
	vals := botAvatar3DShader.NewValues()
	fillBot3DUniforms(vals, pose)
	cv.Draw(p, func(cp *ui.Painter) {
		botAvatar3DShader.Draw(
			cp,
			ui.Rect{X: 0, Y: 0, W: float32(canvasPx), H: float32(canvasPx)},
			shader.Options{Values: vals},
		)
	})
	bot3DCacheMisses.Add(1)

	c.mu.Lock()
	if existing, ok := c.entries[key]; ok {
		c.order.MoveToFront(existing.elem)
		bmp := existing.canvas.Bitmap()
		c.mu.Unlock()
		return bmp
	}
	ent := &bot3DCacheEntry{key: key, canvas: cv}
	ent.elem = c.order.PushFront(ent)
	c.entries[key] = ent
	for c.order.Len() > bot3DCacheMaxEntries {
		back := c.order.Back()
		if back == nil {
			break
		}
		old := back.Value.(*bot3DCacheEntry)
		delete(c.entries, old.key)
		c.order.Remove(back)
	}
	c.mu.Unlock()
	return cv.Bitmap()
}

// drawBot3DStatic draws a static 3D Bot avatar via the physical-pixel LRU ui.Canvas cache (0 live shader cost).
func drawBot3DStatic(p *ui.Painter, r ui.Rect, iconID, colorID string, dipSize float32, mood BotAvatarMood, ringState uint8, restProfile BotAvatarRestProfile) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	dark := p.Theme() != nil && p.Theme().Dark
	canvasDip := r.W
	if r.H < canvasDip {
		canvasDip = r.H
	}
	if dipSize <= 0 {
		dipSize = canvasDip
	}
	scale := p.Scale()
	if scale <= 0 {
		scale = 1
	}
	canvasPx := int(math.Ceil(float64(canvasDip * scale)))
	if canvasPx < 8 {
		canvasPx = 8
	}
	// Center square draw rect inside r
	side := canvasDip
	dst := ui.Rect{
		X: r.X + (r.W-side)*0.5,
		Y: r.Y + (r.H-side)*0.5,
		W: side,
		H: side,
	}
	pose := staticPoseForMood(iconID, colorID, dark, dipSize, side, mood, ringState, restProfile)
	bmp := globalBot3DCache.getOrDraw(p, pose, mood, canvasPx, restProfile)
	if bmp != nil {
		p.Image(bmp, dst, ui.FillBox)
	}
}

// drawBot3DLive draws a single live frame directly via the Kage fragment shader.
func drawBot3DLive(p *ui.Painter, r ui.Rect, vals *shader.Values, pose bot3DPose) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	side := r.W
	if r.H < side {
		side = r.H
	}
	dst := ui.Rect{
		X: r.X + (r.W-side)*0.5,
		Y: r.Y + (r.H-side)*0.5,
		W: side,
		H: side,
	}
	pose.CanvasDip = side
	fillBot3DUniforms(vals, pose)
	botAvatar3DShader.Draw(p, dst, shader.Options{Values: vals})
	bot3DLiveShaderDraws.Add(1)
}

// pickRandomBot3DAppearance chooses a cheerful random (shape, color) pair from the 14 shapes x 10 vivid colors
// (excluding graphite, avoiding repeating the immediately previous shape or color) for the New Bot dialog (V5.10 §六.2).
var (
	lastRandomBot3DMu    sync.Mutex
	lastRandomBot3DShape string
	lastRandomBot3DColor string
)

func pickRandomBot3DAppearance() (shapeID, colorID string) {
	vividColors := make([]string, 0, len(botColorPresets)-1)
	for _, c := range botColorPresets {
		if c.ID != "graphite" {
			vividColors = append(vividColors, c.ID)
		}
	}
	lastRandomBot3DMu.Lock()
	defer lastRandomBot3DMu.Unlock()

	sIdx := rand.IntN(len(bot3DShapePresets))
	if bot3DShapePresets[sIdx].ID == lastRandomBot3DShape {
		sIdx = (sIdx + 1 + rand.IntN(len(bot3DShapePresets)-1)) % len(bot3DShapePresets)
	}
	cIdx := rand.IntN(len(vividColors))
	if vividColors[cIdx] == lastRandomBot3DColor {
		cIdx = (cIdx + 1 + rand.IntN(len(vividColors)-1)) % len(vividColors)
	}
	shapeID = bot3DShapePresets[sIdx].ID
	colorID = vividColors[cIdx]
	lastRandomBot3DShape = shapeID
	lastRandomBot3DColor = colorID
	return shapeID, colorID
}

// bot3DPickerSurfaceBg returns the exact container fill color of renderBot3DAppearancePicker so
// the active color swatch's inner cutout ring blends seamlessly in both Light and Dark themes.
func bot3DPickerSurfaceBg() s.Color {
	return s.LightDark(s.Hex("#F5F5F5"), s.Hex("#1A1A1A"))
}

// renderBot3DStaticFixed renders a static-value rim-free 3D Bot avatar without registering a reactive Effect
// (zero StaticEffects overhead for constant icon/color slots like palette/settings/schedules/quickchat).
func renderBot3DStaticFixed(iconID, colorID string, boxSize float32) ui.Element {
	return renderBot3DStaticFixedWithProfile(iconID, colorID, boxSize, RestPoseCenter)
}

func renderBot3DStaticFixedWithProfile(iconID, colorID string, boxSize float32, restProfile BotAvatarRestProfile) ui.Element {
	if boxSize <= 0 {
		boxSize = 24
	}
	normIcon := protocol.NormalizeBotAvatarIcon(iconID)
	normColor := protocol.NormalizeBotAvatarColor(colorID)
	box := ui.Box().Style(
		s.Size(boxSize),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	)
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		drawBot3DStatic(p, r, normIcon, normColor, boxSize, BotMoodIdle, 0, restProfile)
	})
	return box
}

// renderBot3DStaticCanvas renders a reactive rim-free static 3D Bot avatar (Tier 3 <=24px & static cells)
// backed strictly by the physical-pixel LRU ui.Canvas cache.
func renderBot3DStaticCanvas(getIcon func() string, getColor func() string, boxSize float32) ui.Element {
	return renderBot3DStaticCanvasWithProfile(getIcon, getColor, boxSize, RestPoseCenter)
}

func renderBot3DStaticCanvasWithProfile(getIcon func() string, getColor func() string, boxSize float32, restProfile BotAvatarRestProfile) ui.Element {
	if boxSize <= 0 {
		boxSize = 24
	}
	box := ui.Box().Style(
		s.Size(boxSize),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	)
	curIcon := protocol.DefaultBotAvatarIcon
	curColor := protocol.DefaultBotAvatarColor
	ui.Effect(func() {
		curIcon = protocol.NormalizeBotAvatarIcon(getIcon())
		curColor = protocol.NormalizeBotAvatarColor(getColor())
		box.Repaint()
	})
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		drawBot3DStatic(p, r, curIcon, curColor, boxSize, BotMoodIdle, 0, restProfile)
	})
	return box
}

// renderBot3DAppearancePicker renders the unified V5.10 §六 Bot 3D Appearance Picker:
// - 2x7 grid of 14 static 3D shapes with SDF-following contour outline ring on hover/selected
// - 1px hairline divider
// - 11 dual-mode color swatch circles (single row in lg / >=320px compact; 6+5 fallback <320px)
func renderBot3DAppearancePicker(
	selectedShapeID *ui.Signal[string],
	selectedColorID *ui.Signal[string],
	compact bool,
	wideSig *ui.Memo[bool],
	innerRingBg s.Color,
	onChange func(shapeID, colorID string),
) {
	cellSize := float32(46)
	avatarDip := float32(36)
	colGap := float32(7)
	rowGap := float32(8)
	dotSlot := float32(28)
	dotSize := float32(24)
	dotGap := float32(6)
	padV := float32(12)
	padH := float32(12)
	if compact {
		cellSize = 40
		avatarDip = 32
		colGap = 4
		rowGap = 6
		dotSlot = 24
		dotSize = 20
		dotGap = 0
		padV = 0
		padH = 0
	}

	pickerBg := bot3DPickerSurfaceBg()
	if compact {
		pickerBg = s.Transparent
	}
	if innerRingBg == (s.Color{}) {
		innerRingBg = bot3DPickerSurfaceBg()
	}

	outerStyle := []s.Attr{
		s.Width(s.Fill),
		s.Gap(12),
	}
	if !compact {
		outerStyle = append(outerStyle,
			s.Radius(12),
			s.Padding(padV, padH),
			s.Gap(10),
			s.Background(pickerBg),
			s.BorderWidth(0.5),
			s.BorderColor(s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(255, 255, 255, 0.08))),
		)
	}

	ui.Column().Style(outerStyle...).Children(func() {
		// 1. 2x7 Grid of 14 3D shapes (zero live shader loops; LRU cached with SDF contour ring)
		ui.Column().Style(s.Width(s.Fill), s.Gap(rowGap), s.Align(s.Center)).Children(func() {
			for rowIdx := 0; rowIdx < 2; rowIdx++ {
				start := rowIdx * 7
				end := start + 7
				if end > len(bot3DShapePresets) {
					end = len(bot3DShapePresets)
				}
				rowShapes := bot3DShapePresets[start:end]
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(colGap)).Children(func() {
					for _, shPreset := range rowShapes {
						item := shPreset
						hovered := ui.NewSignal(false)
						shapeName := item.DisplayName()
						btn := ui.ButtonBase().
							Label(tUIf("avatar.shape_a11y", shapeName)).
							Tooltip(shapeName).
							Style(
								s.Height(cellSize),
								s.Radius(10),
								s.Background(s.Transparent),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Pressed(s.Scale(0.94)),
								ui.Animate(&ui.Transition{Pose: true, Animation: animPress120}),
							).
							OnHover(func(in bool) {
								hovered.Set(in)
							}).
							OnClick(func() {
								selectedShapeID.Set(item.ID)
								if onChange != nil {
									onChange(item.ID, protocol.NormalizeBotAvatarColor(selectedColorID.Peek()))
								}
							})
						if compact {
							btn.Style(s.Grow(1), s.MinWidth(0))
						} else {
							btn.Style(s.Width(cellSize), s.NoShrink(true))
						}
						ui.Effect(func() {
							_ = selectedShapeID.Get()
							_ = selectedColorID.Get()
							_ = hovered.Get()
							btn.Repaint()
						})
						btn.Draw(func(p *ui.Painter, r ui.Rect) {
							sel := protocol.NormalizeBotAvatarIcon(selectedShapeID.Peek()) == item.ID
							col := protocol.NormalizeBotAvatarColor(selectedColorID.Peek())
							var ring uint8
							if sel {
								ring = 2
							} else if hovered.Peek() {
								ring = 1
							}
							side := r.W
							if r.H < side {
								side = r.H
							}
							effDip := avatarDip
							if maxDip := side - 8; maxDip > 12 && effDip > maxDip {
								effDip = maxDip
							}
							drawBot3DStatic(p, r, item.ID, col, effDip, BotMoodIdle, ring, RestPoseLookUpRight)
						})
					}
				})
			}
		})

		// 2. Crisp 0.5dip hairline divider
		ui.Box().Style(
			s.Width(s.Fill),
			s.Height(0),
			s.BorderWidth(0.5, 0, 0, 0),
			s.BorderColor(hairlineSubtleColor()),
		)

		// 3. 11-Color Swatch Row (single row in lg or wide compact; 6+5 fallback when narrow)
		renderSwatches := func(rows [][]botColorPreset, gap float32) {
			ui.Column().Style(s.Width(s.Fill), s.Gap(gap), s.Align(s.Center)).Children(func() {
				for _, rItems := range rows {
					items := rItems
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(gap)).Children(func() {
						for _, cp := range items {
							sw := cp
							colorName := sw.DisplayName()
							ui.ButtonBase().
								Label(tUIf("avatar.color_a11y", colorName)).
								Tooltip(colorName).
								Style(
									s.Size(dotSlot),
									s.Radius(999),
									s.Align(s.Center),
									s.Justify(s.Center),
									s.NoShrink(true),
									s.Hover(s.Scale(1.12)),
									s.Pressed(s.Scale(0.92)),
									ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: animPress120}),
									s.Dynamic(func() s.Attr {
										active := protocol.NormalizeBotAvatarColor(selectedColorID.Get()) == sw.ID
										if active {
											return s.Of(
												s.Scale(1.04),
												s.Background(innerRingBg),
												s.BorderWidth(1.5),
												s.BorderColor(s.Palette.TextMuted),
												s.Padding(2),
											)
										}
										return s.Of(
											s.Scale(1),
											s.Background(s.Transparent),
											s.BorderWidth(0),
											s.Padding(0),
										)
									}),
								).
								OnClick(func() {
									selectedColorID.Set(sw.ID)
									if onChange != nil {
										onChange(protocol.NormalizeBotAvatarIcon(selectedShapeID.Peek()), sw.ID)
									}
								}).
								Children(func() {
									ui.Box().Style(
										s.Size(dotSize),
										s.MaxWidth(s.Fill),
										s.MaxHeight(s.Fill),
										s.Radius(999),
										s.Background(bot3DBodyColorForID(sw.ID)),
										s.BorderWidth(1),
										s.BorderColor(s.LightDark(s.RGBA(0, 0, 0, 0.12), s.RGBA(255, 255, 255, 0.16))),
									)
								})
						}
					})
				}
			})
		}

		if compact && wideSig != nil {
			ui.Show(wideSig, func() {
				renderSwatches([][]botColorPreset{botColorPresets}, dotGap)
			}, func() {
				renderSwatches([][]botColorPreset{botColorPresets[:6], botColorPresets[6:]}, 6)
			})
		} else {
			renderSwatches([][]botColorPreset{botColorPresets}, dotGap)
		}
	})
}

// bot3DSwatchColorHex returns the calibrated Front color hex directly from bot3DPalette (single source of truth).
func bot3DSwatchColorHex(colorID string, dark bool) string {
	norm := strings.ToLower(strings.TrimSpace(colorID))
	mat := lookupBot3DMaterial(norm, dark)
	return mat.FrontHex
}
