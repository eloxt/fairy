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

// bot3DShapePreset defines one of the 14 V2.17 / V5.10 volumetric 3D Bot avatar shapes.
type bot3DShapePreset struct {
	Index      int32
	ID         string
	Name       string
	RestRoll   float32 // static resting Z-roll in degrees (eyes stay upright)
	EyeOffsetX float32 // normalized eye anchor offset X (fraction of D)
	EyeOffsetY float32 // normalized eye anchor offset Y (fraction of D)
}

// bot3DShapePresets matches protocol.ValidBotAvatarIcons in exact 2x7 picker order (V5.10 §一.3).
var bot3DShapePresets = []bot3DShapePreset{
	{Index: 0, ID: "blob", Name: "柔豆", RestRoll: 4, EyeOffsetX: 0, EyeOffsetY: 0},
	{Index: 1, ID: "cloud", Name: "云朵", RestRoll: -4, EyeOffsetX: 0, EyeOffsetY: 0.05},
	{Index: 2, ID: "square", Name: "方块", RestRoll: -16, EyeOffsetX: 0, EyeOffsetY: 0},
	{Index: 3, ID: "sparkle", Name: "闪星", RestRoll: -10, EyeOffsetX: 0, EyeOffsetY: 0},
	{Index: 4, ID: "clover", Name: "四叶草", RestRoll: 12, EyeOffsetX: 0, EyeOffsetY: 0},
	{Index: 5, ID: "heart", Name: "爱心", RestRoll: -10, EyeOffsetX: 0, EyeOffsetY: -0.02},
	{Index: 6, ID: "flower", Name: "花瓣", RestRoll: 10, EyeOffsetX: 0, EyeOffsetY: 0},
	{Index: 7, ID: "teardrop", Name: "水滴", RestRoll: -14, EyeOffsetX: 0, EyeOffsetY: 0.06},
	{Index: 8, ID: "tablet", Name: "胶囊", RestRoll: -14, EyeOffsetX: 0, EyeOffsetY: 0},
	{Index: 9, ID: "wedge", Name: "饭团", RestRoll: 10, EyeOffsetX: -0.02, EyeOffsetY: 0.05},
	{Index: 10, ID: "house", Name: "小屋", RestRoll: -10, EyeOffsetX: 0, EyeOffsetY: 0.05},
	{Index: 11, ID: "star", Name: "六角星", RestRoll: -8, EyeOffsetX: 0, EyeOffsetY: 0},
	{Index: 12, ID: "hex", Name: "六边形", RestRoll: -12, EyeOffsetX: 0, EyeOffsetY: 0},
	{Index: 13, ID: "gem", Name: "菱钻", RestRoll: 8, EyeOffsetX: 0, EyeOffsetY: 0.01},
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

// bot3DMaterialColors holds the V5.10 §二.1 four-channel calibrated soft-clay colors for one theme mode.
type bot3DMaterialColors struct {
	Front     s.Color
	Highlight s.Color
	Rim       s.Color
	Eye       s.Color
}

type bot3DPaletteEntry struct {
	ID    string
	Light bot3DMaterialColors
	Dark  bot3DMaterialColors
}

// bot3DPalette implements the finalized V5.10 §二.1 11-color Light/Dark dual-mode 3D palette.
// Graphite explicitly flips to high-contrast silver-white body + #181818 dark pill eyes in Dark mode.
var bot3DPalette = map[string]bot3DPaletteEntry{
	"graphite": {
		ID:    "graphite",
		Light: bot3DMaterialColors{Front: s.Hex("#1F1F1F"), Highlight: s.Hex("#383838"), Rim: s.Hex("#0D0D0D"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#E6E6E6"), Highlight: s.Hex("#F7F7F7"), Rim: s.Hex("#B8B8B8"), Eye: s.Hex("#181818")},
	},
	"caramel": {
		ID:    "caramel",
		Light: bot3DMaterialColors{Front: s.Hex("#9A6537"), Highlight: s.Hex("#B47C4B"), Rim: s.Hex("#794D27"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#C88B57"), Highlight: s.Hex("#DDA473"), Rim: s.Hex("#9E693C"), Eye: s.Hex("#F5F5F5")},
	},
	"coral": {
		ID:    "coral",
		Light: bot3DMaterialColors{Front: s.Hex("#E53945"), Highlight: s.Hex("#F55B66"), Rim: s.Hex("#B82530"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#FF5C66"), Highlight: s.Hex("#FF8088"), Rim: s.Hex("#CC3B45"), Eye: s.Hex("#F5F5F5")},
	},
	"orange": {
		ID:    "orange",
		Light: bot3DMaterialColors{Front: s.Hex("#E86412"), Highlight: s.Hex("#F88339"), Rim: s.Hex("#B94B0A"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#FF8438"), Highlight: s.Hex("#FFA166"), Rim: s.Hex("#CC601E"), Eye: s.Hex("#F5F5F5")},
	},
	"amber": {
		ID:    "amber",
		Light: bot3DMaterialColors{Front: s.Hex("#D9840B"), Highlight: s.Hex("#ECA02F"), Rim: s.Hex("#AC6506"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#F5AD31"), Highlight: s.Hex("#F9C462"), Rim: s.Hex("#C48418"), Eye: s.Hex("#231A0E")},
	},
	"emerald": {
		ID:    "emerald",
		Light: bot3DMaterialColors{Front: s.Hex("#169A56"), Highlight: s.Hex("#34B572"), Rim: s.Hex("#0E7841"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#2AC774"), Highlight: s.Hex("#52DA92"), Rim: s.Hex("#1B9B57"), Eye: s.Hex("#F5F5F5")},
	},
	"teal": {
		ID:    "teal",
		Light: bot3DMaterialColors{Front: s.Hex("#0F9B8E"), Highlight: s.Hex("#2EB5A8"), Rim: s.Hex("#0A786E"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#25C4B5"), Highlight: s.Hex("#4FD8CB"), Rim: s.Hex("#17998C"), Eye: s.Hex("#F5F5F5")},
	},
	"sky": {
		ID:    "sky",
		Light: bot3DMaterialColors{Front: s.Hex("#1D84FF"), Highlight: s.Hex("#4CA0FF"), Rim: s.Hex("#1264CC"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#4DA3FF"), Highlight: s.Hex("#78BBFF"), Rim: s.Hex("#2A7BD4"), Eye: s.Hex("#F5F5F5")},
	},
	"violet": {
		ID:    "violet",
		Light: bot3DMaterialColors{Front: s.Hex("#7B5CE8"), Highlight: s.Hex("#997FF2"), Rim: s.Hex("#5C3FC0"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#9E82FF"), Highlight: s.Hex("#B8A3FF"), Rim: s.Hex("#775AD4"), Eye: s.Hex("#F5F5F5")},
	},
	"rose": {
		ID:    "rose",
		Light: bot3DMaterialColors{Front: s.Hex("#DF2E88"), Highlight: s.Hex("#F055A4"), Rim: s.Hex("#B21E69"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#FF5CA8"), Highlight: s.Hex("#FF85BE"), Rim: s.Hex("#CC3B7F"), Eye: s.Hex("#F5F5F5")},
	},
	"slate": {
		ID:    "slate",
		Light: bot3DMaterialColors{Front: s.Hex("#737373"), Highlight: s.Hex("#8E8E8E"), Rim: s.Hex("#565656"), Eye: s.Hex("#FFFFFF")},
		Dark:  bot3DMaterialColors{Front: s.Hex("#A3A3A3"), Highlight: s.Hex("#BEBEBE"), Rim: s.Hex("#7D7D7D"), Eye: s.Hex("#F5F5F5")},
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

// botAvatar3DKage renders all 14 volumetric soft-clay 3D Bot shapes with:
// - Fixed top-left key light L = normalize(-0.38, -0.52, 0.76)
// - Velvety Half-Lambert front cushion (no glossy plastic highlights)
// - True Z-axis swept 3D extruded bevel/rim with subtle crease AO and zero dirty drop shadow
// - Upright dual vertical pill eyes with curved 3D gaze lead, perspective foreshortening,
//   <=24px legibility guard, and 5-state expression modes (neutral/blink, ^ ^ smile, half-lid)
// - Optional SDF-following outer contour ring for picker hover/selected states
// Output is premultiplied RGBA as required by MyGo Kage shaders.
const botAvatar3DKage = `package main

var Shape float
var RestRoll float
var BodyPose vec4   // x: yaw(rad), y: pitch(rad), z: dynamicRoll(rad), w: shapeScale
var BodyXform vec4  // x: scaleX, y: scaleY, z: floatY(uv), w: dipSize
var EyeAnchor vec4  // x: offsetX(frac D), y: offsetY(frac D), z: gazeX(-1..1), w: gazeY(-1..1)
var EyeParams vec4  // x: eyeOpen(0..1.2), y: eyeScaleW, z: eyeScaleH, w: eyeMode(0=pill,1=smile,2=halflid)
var RingParams vec4 // x: ringAlpha, y: ringGapUV, z: ringStrokeUV, w: canvasDip
var FrontCol vec4
var HighCol vec4
var RimCol vec4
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
	// Plump marshmallow heart (screen y-down -> IQ heart space y-up)
	u := vec2(abs(p.x)*0.84, 0.50-p.y*0.86)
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
	q := vec2(abs(p.x), p.y)
	// Symmetric pentagon: peak (0,-0.70), eave (0.72,-0.08), bottom (0.62,0.66)
	e1 := sdSegment(q, vec2(0.0, -0.70), vec2(0.72, -0.08))
	e2 := sdSegment(q, vec2(0.72, -0.08), vec2(0.62, 0.66))
	e3 := sdSegment(q, vec2(0.62, 0.66), vec2(0.0, 0.66))
	d := min(min(e1, e2), e3)
	// Signed interior check via 3 outward half-planes
	// Roof normal pointing up-right: normalize(0.62, -0.72) = (0.6527, -0.7576)
	h1 := dot(q-vec2(0.0, -0.70), vec2(0.6527, -0.7576))
	// Wall normal pointing right-down: normalize(0.74, 0.10) = (0.9910, 0.1339)
	h2 := dot(q-vec2(0.72, -0.08), vec2(0.9910, 0.1339))
	// Bottom normal pointing down: (0, 1)
	h3 := q.y - 0.66
	inside := max(max(h1, h2), h3)
	if inside < 0.0 {
		d = -d
	}
	return d - 0.15
}

func evalShapeSDF(p vec2, idx int) float {
	if idx == 0 {
		// 0: blob (playful organic jelly-pebble with gentle cheek asymmetry)
		d1 := sdCircle(p-vec2(-0.24, -0.14), 0.57)
		d2 := sdCircle(p-vec2(0.24, 0.08), 0.62)
		d3 := sdCircle(p-vec2(-0.14, 0.24), 0.50)
		return smin(smin(d1, d2, 0.34), d3, 0.32)
	}
	if idx == 1 {
		// 1: cloud (fluffy soft cloud)
		dTop := sdCircle(p-vec2(0.0, -0.18), 0.50)
		dL := sdCircle(p-vec2(-0.46, 0.14), 0.40)
		dR := sdCircle(p-vec2(0.46, 0.14), 0.40)
		dBot := sdBox(p-vec2(0.0, 0.28), vec2(0.45, 0.14), 0.14)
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
		// 5: heart (plump rounded heart)
		return sdHeartUnit(p)
	}
	if idx == 6 {
		// 6: flower (6-petal plump blossom around full center disk per V5.10 §一.3)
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
		// 7: teardrop (plump soft raindrop, tip at top, cozy belly at bottom)
		// sdUnevenCapsule expects base at (0,0) and tip at (0, +h), so flip y
		return sdUnevenCapsule(vec2(p.x, 0.22-p.y), 0.67, 0.17, 0.86)
	}
	if idx == 8 {
		// 8: tablet (~1.48:1 horizontal rounded pill)
		return sdBox(p, vec2(0.28, 0.0), 0.58)
	}
	if idx == 9 {
		// 9: wedge (plump onigiri rounded triangle, apex up)
		return sdEqTriangle(vec2(p.x, -p.y+0.12), 0.62) - 0.24
	}
	if idx == 10 {
		// 10: house (cozy pitched-roof house)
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

func shapeField(p vec2, idx int, totalRoll, scale, sx, sy, cosYaw, cosPitch float) float {
	q := p
	// Undo 3D foreshortening
	q.x /= max(cosYaw, 0.68)
	q.y /= max(cosPitch, 0.68)
	// Undo breathing squash/stretch
	q.x /= max(sx, 0.5)
	q.y /= max(sy, 0.5)
	// Apply shape roll
	q = rot2(q, -totalRoll)
	invScale := 1.0 / max(scale, 0.01)
	return evalShapeSDF(q*invScale, idx) * scale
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

	cosYaw := cos(yaw)
	cosPitch := cos(pitch)

	// True 3D Z-axis extrusion vector: resting subtle down-right depth opposite upper-left key light
	// plus dynamic perspective shift as head rotates by (yaw, pitch).
	smallGuard := 1.0
	if dipSize <= 24.5 {
		smallGuard = 0.82
	}
	extrude := (vec2(0.038, 0.084) + vec2(-sin(yaw), sin(pitch))*0.24) * scale * smallGuard

	// Front face SDF
	dFront := shapeField(uv, idx, totalRoll, scale, sx, sy, cosYaw, cosPitch)

	// Swept 5-tap solid 3D extruded side wall SDF
	dSide := dFront
	for i := 1; i <= 5; i++ {
		t := float(i) * 0.2
		dt := shapeField(uv-extrude*t, idx, totalRoll, scale, sx, sy, cosYaw, cosPitch)
		if dt < dSide {
			dSide = dt
		}
	}

	dOuter := min(dFront, dSide)
	outerAlpha := smoothstep(aa*1.15, -aa*1.15, dOuter)
	frontAlpha := smoothstep(aa*1.05, -aa*1.05, dFront)

	// Soft-clay rim color (softened ~25% contrast at <=24px per V5.10 §三.3)
	rimBase := RimCol.rgb
	if dipSize <= 24.5 {
		rimBase = mix(rimBase, FrontCol.rgb, 0.25)
	}

	// Fixed top-left key light L = normalize(-0.38, -0.52, 0.76) (V5.10 §一.4)
	L := normalize(vec3(-0.38, -0.52, 0.76))

	// Front face pillow normal via central differences
	eps := max(aa*1.5, 0.012*scale)
	gx := shapeField(uv+vec2(eps, 0.0), idx, totalRoll, scale, sx, sy, cosYaw, cosPitch) -
		shapeField(uv-vec2(eps, 0.0), idx, totalRoll, scale, sx, sy, cosYaw, cosPitch)
	gy := shapeField(uv+vec2(0.0, eps), idx, totalRoll, scale, sx, sy, cosYaw, cosPitch) -
		shapeField(uv-vec2(0.0, eps), idx, totalRoll, scale, sx, sy, cosYaw, cosPitch)
	grad := vec2(gx, gy)
	gLen := length(grad)
	if gLen > 0.0001 {
		grad /= gLen
	}

	// Velvety soft-clay cushion bevel + gentle global dome
	bevelW := 0.28 * scale
	edge := clamp(-dFront/max(bevelW, 0.01), 0.0, 1.0)
	bevelSlope := (1.0 - edge) * (1.0 - edge) * 0.68
	nxy := grad*bevelSlope + (uv/max(scale, 0.01))*0.24 + vec2(sin(yaw), -sin(pitch))*0.30
	nz := sqrt(max(0.12, 1.0-min(dot(nxy, nxy), 0.88)))
	N := normalize(vec3(nxy, nz))

	// Half-Lambert soft-clay shading (10-14% soft highlight lift, 6-8% bevel AO, zero plastic specular)
	hl := dot(N, L)*0.5 + 0.5
	hiFactor := smoothstep(0.46, 0.96, hl) * 0.78
	shadeFactor := smoothstep(0.52, 0.12, hl) * (0.14 + (1.0-edge)*0.12)
	frontRGB := mix(FrontCol.rgb, HighCol.rgb, hiFactor)
	frontRGB = mix(frontRGB, rimBase, shadeFactor)

	// Side-wall 3D rim shading with subtle bevel AO right below front edge
	sideShade := clamp(dot(normalize(vec3(grad, 0.25)), L)*0.5+0.5, 0.0, 1.0)
	sideRGB := mix(rimBase*0.90, mix(rimBase, FrontCol.rgb, 0.24), sideShade)
	creaseAO := 1.0 - 0.08*smoothstep(0.08*scale, 0.0, max(dFront, 0.0))
	sideRGB *= creaseAO

	bodyRGB := mix(sideRGB, frontRGB, frontAlpha)

	// --- Dual upright vertical pill eyes (V5.10 §一.5) ---
	// Visual diameter D_uv ~= 1.84 * scale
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
	// Curved 3D eye lead up to 13% of D/2
	eyeLead := vec2(gazeX, gazeY) * (0.13 * 0.5 * dUV)
	// Anchor offset (in upright space, gently scaled with body squash)
	anchor := vec2(EyeAnchor.x*sx, EyeAnchor.y*sy) * dUV
	// Eyes stay UPRIGHT (not tilted by static RestRoll), only follow dynamic mood/hover roll!
	ePos := rot2(uv-anchor-eyeLead, -dynRoll)

	halfGap := 0.5 * eyeGap * max(cosYaw, 0.72)
	absG := abs(gazeX)
	nearScaleX := max(0.86, cosYaw)
	farScaleX := max(0.78, cosYaw*(1.0-0.12*absG))
	leftScaleX := nearScaleX
	rightScaleX := farScaleX
	if gazeX < 0.0 {
		leftScaleX = farScaleX
		rightScaleX = nearScaleX
	}

	eyeOpen := max(EyeParams.x, 0.05)
	eScaleW := EyeParams.y
	eScaleH := EyeParams.z
	eMode := EyeParams.w

	leftHalfW := 0.5 * eyeW * eScaleW * leftScaleX
	rightHalfW := 0.5 * eyeW * eScaleW * rightScaleX
	eyeHalfH := 0.5 * eyeH * eScaleH * eyeOpen

	dEyeL := evalOneEye(ePos-vec2(-halfGap, 0.0), leftHalfW, eyeHalfH, eMode, -1.0)
	dEyeR := evalOneEye(ePos-vec2(halfGap, 0.0), rightHalfW, eyeHalfH, eMode, 1.0)
	dEyes := min(dEyeL, dEyeR)
	eyeAlpha := smoothstep(aa*1.05, -aa*1.05, dEyes) * frontAlpha

	finalRGB := mix(bodyRGB, EyeCol.rgb, eyeAlpha)
	finalAlpha := outerAlpha

	// Optional SDF-following outer contour ring for picker hover/selected state (V5.10 §六.1)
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
	uBot3DBodyPose   = botAvatar3DShader.Uniform("BodyPose")
	uBot3DBodyXform  = botAvatar3DShader.Uniform("BodyXform")
	uBot3DEyeAnchor  = botAvatar3DShader.Uniform("EyeAnchor")
	uBot3DEyeParams  = botAvatar3DShader.Uniform("EyeParams")
	uBot3DRingParams = botAvatar3DShader.Uniform("RingParams")
	uBot3DFrontCol   = botAvatar3DShader.Uniform("FrontCol")
	uBot3DHighCol    = botAvatar3DShader.Uniform("HighCol")
	uBot3DRimCol     = botAvatar3DShader.Uniform("RimCol")
	uBot3DEyeCol     = botAvatar3DShader.Uniform("EyeCol")
	uBot3DRingCol    = botAvatar3DShader.Uniform("RingCol")
)

// bot3DPose holds all instantaneous per-frame parameters passed into the 3D Kage shader.
type bot3DPose struct {
	ShapeID     string
	ColorID     string
	Dark        bool
	DipSize     float32 // logical avatar visual slot DIP size (e.g. 20, 28, 32, 40, 64, 96)
	CanvasDip   float32 // logical canvas DIP size (== DipSize normally, > DipSize for picker ring or 116px hero overflow)
	YawDeg      float32 // head yaw in degrees (±20)
	PitchDeg    float32 // head pitch in degrees (±20)
	DynRollDeg  float32 // dynamic Z-roll in degrees (mood tilt + hover roll)
	ScaleX      float32 // horizontal squash/stretch (default 1)
	ScaleY      float32 // vertical squash/stretch (default 1)
	FloatYDip   float32 // vertical floating offset in DIPs
	GazeX       float32 // eye gaze X (-1..1)
	GazeY       float32 // eye gaze Y (-1..1)
	EyeOpen     float32 // vertical eye openness (1.0 normal, 0.08 blink, 0.68 squint)
	EyeScaleW   float32 // eye width multiplier (1.0 normal, 1.12 waiting)
	EyeScaleH   float32 // eye height multiplier (1.0 normal, 1.05 working)
	EyeMode     float32 // 0=pill, 1=smile '^ ^', 2=half-lid
	RingState   uint8   // 0=none, 1=hover, 2=selected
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
func staticPoseForMood(iconID, colorID string, dark bool, dipSize, canvasDip float32, mood BotAvatarMood, ringState uint8) bot3DPose {
	pose := defaultBot3DPose(iconID, colorID, dark, dipSize, canvasDip)
	pose.RingState = ringState
	switch mood {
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

	vals.Float(uBot3DShape, float32(sh.Index)).
		Float(uBot3DRestRoll, restRollRad).
		Vec4(uBot3DBodyPose, yawRad, pitchRad, dynRollRad, shapeScale).
		Vec4(uBot3DBodyXform, sx, sy, floatYUV, dipSize).
		Vec4(uBot3DEyeAnchor, sh.EyeOffsetX, sh.EyeOffsetY, pose.GazeX, pose.GazeY).
		Vec4(uBot3DEyeParams, eyeOpen, eyeW, eyeH, pose.EyeMode).
		Vec4(uBot3DRingParams, ringAlpha, ringGapUV, ringStrokeUV, canvasDip).
		Color(uBot3DFrontCol, mat.Front).
		Color(uBot3DHighCol, mat.Highlight).
		Color(uBot3DRimCol, mat.Rim).
		Color(uBot3DEyeCol, mat.Eye).
		Color(uBot3DRingCol, ringCol)
}

// --- Physical-Pixel LRU ui.Canvas Bitmap Cache (Tier 3 <=24px & resting/picker static bitmaps) ---

const bot3DCacheMaxEntries = 128

type bot3DCacheKey struct {
	shapeIdx     int32
	colorID      string
	dark         bool
	canvasPx     int
	dipSizeX10   int
	canvasDipX10 int
	mood         BotAvatarMood
	ringState    uint8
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
}

func (c *bot3DCanvasLRU) getOrDraw(p *ui.Painter, pose bot3DPose, mood BotAvatarMood, canvasPx int) *ui.Bitmap {
	if canvasPx < 1 {
		canvasPx = 1
	}
	sh := lookupBot3DShape(pose.ShapeID)
	key := bot3DCacheKey{
		shapeIdx:     sh.Index,
		colorID:      protocol.NormalizeBotAvatarColor(pose.ColorID),
		dark:         pose.Dark,
		canvasPx:     canvasPx,
		dipSizeX10:   int(math.Round(float64(pose.DipSize * 10))),
		canvasDipX10: int(math.Round(float64(pose.CanvasDip * 10))),
		mood:         mood,
		ringState:    pose.RingState,
	}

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
func drawBot3DStatic(p *ui.Painter, r ui.Rect, iconID, colorID string, dipSize float32, mood BotAvatarMood, ringState uint8) {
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
	pose := staticPoseForMood(iconID, colorID, dark, dipSize, side, mood, ringState)
	bmp := globalBot3DCache.getOrDraw(p, pose, mood, canvasPx)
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
		drawBot3DStatic(p, r, normIcon, normColor, boxSize, BotMoodIdle, 0)
	})
	return box
}

// renderBot3DStaticCanvas renders a reactive rim-free static 3D Bot avatar (Tier 3 <=24px & static cells)
// backed strictly by the physical-pixel LRU ui.Canvas cache.
func renderBot3DStaticCanvas(getIcon func() string, getColor func() string, boxSize float32) ui.Element {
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
		drawBot3DStatic(p, r, curIcon, curColor, boxSize, BotMoodIdle, 0)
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
			s.BorderWidth(1),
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
						btn := ui.ButtonBase().
							Label("头像 "+item.Name).
							Tooltip(item.Name).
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
							drawBot3DStatic(p, r, item.ID, col, effDip, BotMoodIdle, ring)
						})
					}
				})
			}
		})

		// 2. Crisp 1px hairline divider
		ui.Box().Style(
			s.Width(s.Fill),
			s.Height(1),
			s.Background(s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(255, 255, 255, 0.08))),
		)

		// 3. 11-Color Swatch Row (single row in lg or wide compact; 6+5 fallback when narrow)
		renderSwatches := func(rows [][]botColorPreset, gap float32) {
			ui.Column().Style(s.Width(s.Fill), s.Gap(gap), s.Align(s.Center)).Children(func() {
				for _, rItems := range rows {
					items := rItems
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(gap)).Children(func() {
						for _, cp := range items {
							sw := cp
							ui.ButtonBase().
								Label("颜色 "+sw.Name).
								Tooltip(sw.Name).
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
										s.Background(botIconColorForID(sw.ID)),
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

// bot3DSwatchColorHex returns the calibrated Front color hex for a color ID (used in tests).
func bot3DSwatchColorHex(colorID string, dark bool) string {
	norm := strings.ToLower(strings.TrimSpace(colorID))
	p := lookupBotColorPreset(norm)
	if dark {
		if p.ID == "graphite" {
			return "#E6E6E6"
		}
		return p.DarkIconHex
	}
	if p.ID == "graphite" {
		return "#1F1F1F"
	}
	return p.LightHex
}
