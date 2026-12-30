package main

import (
	"hash/fnv"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

// botAvatarGazeHandle bridges outer-container pointer hover/move events to an inner 3D Bot avatar
// WITHOUT registering OnPointerMove on the inner avatar canvas (respecting MyGo ui/input.go:807).
type botAvatarGazeHandle struct {
	mu         sync.Mutex
	radius     float32
	hovered    bool
	hasPointer bool
	targetX    float32
	targetY    float32
	outerEl    ui.Element
	avatarEl   ui.Element
	repaint    func()
}

func newBotAvatarGazeHandle(radius float32) *botAvatarGazeHandle {
	if radius <= 0 {
		radius = 140
	}
	return &botAvatarGazeHandle{radius: radius}
}

// AttachHotzone binds OnHover and OnPointerMove to the outermost hotzone container (e.g. sidebar row,
// pinned tile, compact rail item, dialog panel, or hero wrapper).
func (g *botAvatarGazeHandle) AttachHotzone(outerEl ui.Element) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.outerEl = outerEl
	g.mu.Unlock()

	outerEl.OnHover(func(in bool) {
		g.mu.Lock()
		g.hovered = in
		if !in {
			g.hasPointer = false
			g.targetX = 0
			g.targetY = 0
		}
		rep := g.repaint
		g.mu.Unlock()
		if rep != nil {
			rep()
		}
	})

	outerEl.OnPointerMove(func(x, y float32) {
		g.mu.Lock()
		g.hovered = true
		var cx, cy float32
		hasBounds := false
		if g.outerEl.Valid() && g.avatarEl.Valid() {
			or := g.outerEl.Bounds()
			ar := g.avatarEl.Bounds()
			if ar.W > 0 && ar.H > 0 && or.W > 0 && or.H > 0 {
				cx = (ar.X + ar.W*0.5) - or.X
				cy = (ar.Y + ar.H*0.5) - or.Y
				hasBounds = true
			}
		}
		if !hasBounds && g.outerEl.Valid() {
			or := g.outerEl.Bounds()
			if or.W > 0 && or.H > 0 {
				cx = or.W * 0.5
				cy = or.H * 0.5
				hasBounds = true
			}
		}
		if hasBounds {
			dx := float64(x - cx)
			dy := float64(y - cy)
			r := float64(g.radius)
			g.targetX = float32(math.Tanh(dx / r))
			g.targetY = float32(math.Tanh(dy / r))
			g.hasPointer = true
		}
		rep := g.repaint
		g.mu.Unlock()
		if rep != nil {
			rep()
		}
	})
}

func (g *botAvatarGazeHandle) setAvatarTarget(avatarEl ui.Element, repaint func()) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.avatarEl = avatarEl
	g.repaint = repaint
	g.mu.Unlock()
}

func (g *botAvatarGazeHandle) snapshot() (hovered, hasPointer bool, tx, ty float32) {
	if g == nil {
		return false, false, 0, 0
	}
	g.mu.Lock()
	hovered, hasPointer, tx, ty = g.hovered, g.hasPointer, g.targetX, g.targetY
	g.mu.Unlock()
	return
}

// Reset smoothly clears hover gaze target back to center (0, 0) and schedules a repaint
// (used when starting pinned/sidebar drag or losing focus).
func (g *botAvatarGazeHandle) Reset() {
	if g == nil {
		return
	}
	g.mu.Lock()
	changed := g.hovered || g.hasPointer || g.targetX != 0 || g.targetY != 0
	g.hovered = false
	g.hasPointer = false
	g.targetX = 0
	g.targetY = 0
	rep := g.repaint
	g.mu.Unlock()
	if changed && rep != nil {
		rep()
	}
}

func (g *botAvatarGazeHandle) resetSilent() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.hovered = false
	g.hasPointer = false
	g.targetX = 0
	g.targetY = 0
	g.mu.Unlock()
}

// setDirectTarget is a test/helper hook to drive gaze coordinates deterministically.
func (g *botAvatarGazeHandle) setDirectTarget(hovered bool, tx, ty float32) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.hovered = hovered
	g.hasPointer = hovered
	g.targetX = tx
	g.targetY = ty
	rep := g.repaint
	g.mu.Unlock()
	if rep != nil {
		rep()
	}
}

// stepExpFollow advances a snappy 1st-order exponential follower (alpha = 1 - exp(-dt/tau))
// used during active pointer hover tracking (tau = 20ms, zero overshoot, steady-state lag < 35ms).
func stepExpFollow(pos, target, tau, dt float32) float32 {
	if dt <= 0 {
		return pos
	}
	if dt > 0.05 {
		dt = 0.05
	}
	if tau <= 0.001 {
		return target
	}
	alpha := float32(1.0 - math.Exp(float64(-dt/tau)))
	next := pos + (target-pos)*alpha
	if float32(math.Abs(float64(next-target))) < 0.002 {
		return target
	}
	return next
}

// allowBotAvatarIdleBlink reports whether a scene is permitted to schedule restrained natural
// Idle blink timers (3.2-5.8s). Per V2.17.1 PRD §5.1 & V5.10 §四.1, ONLY non-sidebar large
// companion previews (New Bot 96px dialog preview & Chat Empty 64px Hero) may blink in Idle;
// all left-sidebar scenes and the Inspector Hero stay 100% still with ZERO RepaintAfter timers.
func allowBotAvatarIdleBlink(scene BotAvatarScene) bool {
	switch scene {
	case AvatarSceneModal, AvatarSceneChatEmpty:
		return true
	default:
		return false
	}
}

var (
	bot3DIdleTimersScheduled atomic.Int64
	bot3DLastAnimFPS         atomic.Int32
)

// stepCritSpring advances an exact analytical critically damped spring (zeta = 1.0) over dt seconds.
// Zero overshoot, unconditionally stable at any frame rate.
func stepCritSpring(pos, vel, target, tau, dt float32) (float32, float32) {
	if dt <= 0 {
		return pos, vel
	}
	if dt > 0.05 {
		dt = 0.05
	}
	if tau <= 0.001 {
		return target, 0
	}
	w := 1.0 / tau
	x := pos - target
	e := float32(math.Exp(float64(-w * dt)))
	c1 := x
	c2 := vel + w*x
	newPos := target + (c1+c2*dt)*e
	newVel := (c2 - w*(c1+c2*dt)) * e
	if float32(math.Abs(float64(newPos-target))) < 0.002 && float32(math.Abs(float64(newVel*tau))) < 0.002 {
		return target, 0
	}
	return newPos, newVel
}

func springSettled(pos, vel, target float32) bool {
	return float32(math.Abs(float64(pos-target))) < 0.002 && float32(math.Abs(float64(vel))) < 0.02
}

func isActiveApprovalProgressStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "running", "executing", "in_progress", "started", "streaming":
		return true
	default:
		return false
	}
}

// ResolveBotAvatarMood resolves the 5-state FSM priority for botID:
// WaitingUser > Working > Thinking > Feedback (Completed/Error) > Idle.
// When reactive is true, subscribes to signals unconditionally (for ui.Effect);
// when false, uses Peek() safely inside Draw().
func ResolveBotAvatarMood(sh *ShellUI, botID string, now time.Time, reactive bool) (mood BotAvatarMood, pulse model.BotFeedbackPulse) {
	if sh == nil || sh.App == nil || botID == "" {
		return BotMoodIdle, model.BotFeedbackPulse{}
	}
	app := sh.App

	// Read all reactive dependencies unconditionally when reactive == true so MyGo's effect
	// graph stays 100% deterministic with zero StaticEffects().
	var waitingMap map[string]bool
	var streamingMap map[string]bool
	var feedbackMap map[string]model.BotFeedbackPulse
	var approvalProgMap map[string]protocol.ApprovalProgressEventData
	var bots []protocol.BotDTO
	if reactive {
		if app.BotWaitingUserIDs != nil {
			waitingMap = app.BotWaitingUserIDs.Get()
		}
		if app.StreamingBotIDs != nil {
			streamingMap = app.StreamingBotIDs.Get()
		}
		if app.BotFeedback != nil {
			feedbackMap = app.BotFeedback.Get()
		}
		if app.ApprovalProgress != nil {
			approvalProgMap = app.ApprovalProgress.Get()
		}
		if app.Bots != nil {
			bots = app.Bots.Get()
		}
	} else {
		if app.BotWaitingUserIDs != nil {
			waitingMap = app.BotWaitingUserIDs.Peek()
		}
		if app.StreamingBotIDs != nil {
			streamingMap = app.StreamingBotIDs.Peek()
		}
		if app.BotFeedback != nil {
			feedbackMap = app.BotFeedback.Peek()
		}
		if app.ApprovalProgress != nil {
			approvalProgMap = app.ApprovalProgress.Peek()
		}
		if app.Bots != nil {
			bots = app.Bots.Peek()
		}
	}

	run := app.ActiveRunForBot(botID)
	toolCalls := 0
	if run != nil {
		if reactive {
			if run.ActiveToolCalls != nil {
				toolCalls = run.ActiveToolCalls.Get()
			}
		} else {
			if run.ActiveToolCalls != nil {
				toolCalls = run.ActiveToolCalls.Peek()
			}
		}
	}

	hasActiveApprovalProgress := false
	for _, prog := range approvalProgMap {
		if prog.BotID == botID && isActiveApprovalProgressStatus(prog.Status) {
			hasActiveApprovalProgress = true
			break
		}
	}

	// 1. WaitingUser (highest priority)
	if waitingMap[botID] {
		return BotMoodWaitingUser, model.BotFeedbackPulse{}
	}

	// 2. Working (active tool execution or live approval execution progress; strictly isolated from V2.11 ToolStatus)
	if (run != nil && toolCalls > 0) || hasActiveApprovalProgress {
		return BotMoodWorking, model.BotFeedbackPulse{}
	}

	// 3. Thinking (streaming run or remote multi-device ActiveRunID)
	isStreaming := run != nil || streamingMap[botID]
	if !isStreaming {
		for _, b := range bots {
			if b.ID == botID && b.ActiveRunID != nil && *b.ActiveRunID != "" {
				isStreaming = true
				break
			}
		}
	}
	if isStreaming {
		return BotMoodThinking, model.BotFeedbackPulse{}
	}

	// 4. Transient Feedback pulse (Completed 850ms / Error 1000ms)
	if fb, ok := feedbackMap[botID]; ok && fb.Kind != model.BotFeedbackNone && now.Before(fb.Until) {
		if fb.Kind == model.BotFeedbackCompleted {
			return BotMoodCompleted, fb
		}
		if fb.Kind == model.BotFeedbackError {
			return BotMoodError, fb
		}
	}

	// 5. Idle
	return BotMoodIdle, model.BotFeedbackPulse{}
}

// bot3DAnimEngine holds per-mounted-avatar spring, blink/glance, mood transition, and Q-bounce state.
type bot3DAnimEngine struct {
	rngState uint64

	lastFrame time.Time
	hasFrame  bool

	// Critically damped spring for gaze X/Y, normalized yaw/pitch, waiting-user tilt roll, and hover micro-roll
	gazeX, gazeVelX           float32
	gazeY, gazeVelY           float32
	yawNorm, yawVel           float32
	pitchNorm, pitchVel       float32
	tiltDeg, tiltVel          float32
	hoverRollDeg, hoverRollVel float32
	wasHoverActive            bool
	hoverReturning            bool

	// Mood clock
	lastMood    BotAvatarMood
	moodStart   time.Time
	hasMoodTime bool

	// Transient feedback pulse window tracking (used for ReduceMotion 600ms auto-expiry)
	fbSeq      uint64
	fbStartNow time.Time

	// Pop Q-bounce on shape/color change or entrance (260ms, scale 0.88->1.08->1.0)
	lastShape    string
	lastColor    string
	popStart     time.Time
	popActive    bool
	popFromScale float32
	popPeakScale float32

	// Idle/WaitingUser organic blink & subtle glance scheduler
	nextEventAt  time.Time
	blinkStart   time.Time
	blinkActive  bool
	blinkDouble  bool
	glanceStart  time.Time
	glanceActive bool
	glanceDir    float32
}

var bot3DInstanceSeed atomic.Uint64

func newBot3DAnimEngine(seedKey string, entrancePop bool, restProfile BotAvatarRestProfile) *bot3DAnimEngine {
	h := fnv.New64a()
	_, _ = h.Write([]byte(seedKey))
	seq := bot3DInstanceSeed.Add(1)
	seed := h.Sum64() ^ (seq * 0x9e3779b97f4a7c15)
	if seed == 0 {
		seed = 0x517cc1b727220a95
	}
	restGX, restGY, restYaw, restPitch := bot3DRestPoseParams(restProfile)
	eng := &bot3DAnimEngine{
		rngState:     seed,
		gazeX:        restGX,
		gazeY:        restGY,
		yawNorm:      restYaw / bot3DMaxYawDeg,
		pitchNorm:    restPitch / bot3DMaxPitchDeg,
		popFromScale: 0.88,
		popPeakScale: 1.08,
	}
	if entrancePop {
		eng.popActive = true
		eng.popFromScale = 0.72
		eng.popPeakScale = 1.04
	}
	return eng
}

func (e *bot3DAnimEngine) snapToStaticMood(mood BotAvatarMood, restProfile BotAvatarRestProfile) {
	e.gazeVelX, e.gazeVelY = 0, 0
	e.yawVel, e.pitchVel = 0, 0
	e.tiltVel = 0
	e.hoverRollDeg, e.hoverRollVel = 0, 0
	e.wasHoverActive = false
	e.hoverReturning = false
	if mood == BotMoodIdle {
		restGX, restGY, restYaw, restPitch := bot3DRestPoseParams(restProfile)
		e.gazeX = restGX
		e.gazeY = restGY
		e.yawNorm = restYaw / bot3DMaxYawDeg
		e.pitchNorm = restPitch / bot3DMaxPitchDeg
		e.tiltDeg = 0
		return
	}
	e.gazeX, e.gazeY = 0, 0
	e.yawNorm = 0
	if mood == BotMoodWaitingUser {
		e.pitchNorm = 4.0 / bot3DMaxPitchDeg
		e.tiltDeg = 9.0
	} else {
		e.pitchNorm = 0
		e.tiltDeg = 0
	}
}

func (e *bot3DAnimEngine) nextRand01() float64 {
	// xorshift64*
	x := e.rngState
	x ^= x >> 12
	x ^= x << 25
	x ^= x >> 27
	e.rngState = x
	return float64((x*0x2545F4914F6CDD1D)>>11) / float64(uint64(1)<<53)
}

func (e *bot3DAnimEngine) scheduleNextIdleEvent(now time.Time, waitingUser bool) {
	if waitingUser {
		// V5.10 §五.2: gentle 4.5s blink in WaitingUser
		dur := time.Duration((4.0 + e.nextRand01()*1.0) * float64(time.Second))
		e.nextEventAt = now.Add(dur)
		return
	}
	// V5.10 §五.2: 3.2s - 5.8s interval in Idle
	dur := time.Duration((3.2 + e.nextRand01()*2.6) * float64(time.Second))
	e.nextEventAt = now.Add(dur)
}

// evalBlinkOpen evaluates eyelid openness for a single (110ms) or double (310ms) blink.
func evalBlinkOpen(elapsedSec float32, doubleBlink bool) (open float32, done bool) {
	evalOne := func(t float32) float32 {
		if t < 0 {
			return 1
		}
		if t < 0.035 {
			// Close 35ms: 1.0 -> 0.08
			u := t / 0.035
			return 1.0 - 0.92*u*u
		}
		if t < 0.110 {
			// Open 75ms: 0.08 -> 1.0
			u := (t - 0.035) / 0.075
			inv := 1.0 - u
			return 0.08 + 0.92*(1.0-inv*inv)
		}
		return 1
	}
	if !doubleBlink {
		if elapsedSec >= 0.110 {
			return 1, true
		}
		return evalOne(elapsedSec), false
	}
	// Double blink: 110ms + 90ms gap + 110ms = 310ms
	if elapsedSec >= 0.310 {
		return 1, true
	}
	if elapsedSec < 0.110 {
		return evalOne(elapsedSec), false
	}
	if elapsedSec < 0.200 {
		return 1, false
	}
	return evalOne(elapsedSec - 0.200), false
}

// evalPopScale evaluates the 260ms elastic Q-bounce curve (from -> peak -> 1.0).
func evalPopScale(elapsedSec, fromScale, peakScale float32) (scale float32, done bool) {
	const total = 0.260
	if elapsedSec >= total {
		return 1, true
	}
	if elapsedSec <= 0 {
		return fromScale, false
	}
	u := elapsedSec / total
	if u < 0.48 {
		t := u / 0.48
		// ease-out cubic from fromScale to peakScale
		inv := 1 - t
		return fromScale + (peakScale-fromScale)*(1-inv*inv*inv), false
	}
	t := (u - 0.48) / 0.52
	inv := 1 - t
	return peakScale + (1.0-peakScale)*(1-inv*inv), false
}

// botAvatarLiveOpts configures renderBotAvatarLive.
type botAvatarLiveOpts struct {
	Shell         *ShellUI
	BotID         string // optional; empty for New Bot dialog preview
	Scene         BotAvatarScene
	GetIcon       func() string
	GetColor      func() string
	DipSize       float32        // logical avatar visual size (e.g. 28, 32, 40, 64, 96)
	GetDipSize    func() float32 // optional reactive logical size (e.g. pinned grid 40/44/46px)
	CanvasSize    float32        // optional overflow draw size; defaults to DipSize
	Gaze          *botAvatarGazeHandle
	MaxFPS        float32 // 60 for Hero/Shimmer/Hover; 30 for background non-hover Sidebar Thinking/Working
	EntrancePop   bool    // 260ms elastic entrance (Shimmer row)
	ForceMood     *BotAvatarMood
	WindowFocused *ui.Signal[bool]
	StaticOnly    bool // force Tier 3 static cache (used for <=24px or previews)
}

// renderBotAvatarLive renders a rim-free volumetric 3D Bot avatar with:
//   - Tier 3 (<=24px or StaticOnly): strictly static ui.Canvas LRU cache (0 live shader, 0 CPU)
//   - Tier 1/2 (>24px): automatic zero-CPU static cache when resting, waking smoothly on hover gaze,
//     organic blink/glance, shape/color Q-bounce, or active FSM mood (Thinking/Working/WaitingUser/Feedback)
//   - Window focus gating (0 frames when unfocused/hidden) and ReduceMotion static 5-state compliance
func renderBotAvatarLive(opts botAvatarLiveOpts) ui.Element {
	dipSize := opts.DipSize
	if dipSize <= 0 {
		dipSize = 32
	}
	canvasSize := opts.CanvasSize
	if canvasSize <= 0 {
		canvasSize = dipSize
	}
	getIcon := opts.GetIcon
	if getIcon == nil {
		getIcon = func() string { return protocol.DefaultBotAvatarIcon }
	}
	getColor := opts.GetColor
	if getColor == nil {
		getColor = func() string { return protocol.DefaultBotAvatarColor }
	}

	restProfile := restProfileForScene(opts.Scene)

	// Tier 3 (<=24px or explicitly static): pure LRU cached bitmap, zero shader loops, zero timers.
	if opts.StaticOnly || (opts.GetDipSize == nil && dipSize <= 24.5) {
		return renderBot3DStaticCanvasWithProfile(getIcon, getColor, dipSize, restProfile)
	}

	maxFPS := opts.MaxFPS
	if maxFPS <= 0 {
		maxFPS = 30
	}
	focusSig := opts.WindowFocused
	if focusSig == nil && opts.Shell != nil {
		focusSig = opts.Shell.WindowFocused
	}

	eng := newBot3DAnimEngine(opts.BotID, opts.EntrancePop, restProfile)
	vals := botAvatar3DShader.NewValues()
	curIcon := protocol.DefaultBotAvatarIcon
	curColor := protocol.DefaultBotAvatarColor
	curDipSize := dipSize

	box := ui.Box().Style(
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	)
	if opts.GetDipSize != nil {
		box.Style(s.Dynamic(func() s.Attr {
			sz := opts.GetDipSize()
			if sz <= 0 {
				sz = dipSize
			}
			return s.Size(sz)
		}))
	} else {
		box.Style(s.Size(canvasSize))
	}

	if opts.Gaze != nil {
		opts.Gaze.setAvatarTarget(box, box.Repaint)
	}

	// Reactive bridge: subscribe unconditionally to icon, color, size, focus, and FSM mood signals.
	ui.Effect(func() {
		curIcon = protocol.NormalizeBotAvatarIcon(getIcon())
		curColor = protocol.NormalizeBotAvatarColor(getColor())
		if opts.GetDipSize != nil {
			if sz := opts.GetDipSize(); sz > 0 {
				curDipSize = sz
			} else {
				curDipSize = dipSize
			}
		}
		if focusSig != nil {
			if !focusSig.Get() && opts.Gaze != nil {
				opts.Gaze.resetSilent()
			}
		}
		if opts.Shell != nil && opts.BotID != "" && opts.ForceMood == nil {
			_, _ = ResolveBotAvatarMood(opts.Shell, opts.BotID, time.Now(), true)
		}
		box.Repaint()
	})

	box.Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		iconID := curIcon
		colorID := curColor
		effDipSize := curDipSize
		effCanvasSize := canvasSize
		if opts.GetDipSize != nil {
			effCanvasSize = effDipSize
		}
		dark := p.Theme() != nil && p.Theme().Dark
		now := p.Now()

		// Resolve current mood (non-reactive Peek inside Draw)
		var mood BotAvatarMood
		var fbPulse model.BotFeedbackPulse
		if opts.ForceMood != nil {
			mood = *opts.ForceMood
		} else if opts.Shell != nil && opts.BotID != "" {
			mood, fbPulse = ResolveBotAvatarMood(opts.Shell, opts.BotID, now, false)
		}

		// Window focus & ReduceMotion gates -> pure static cache, ZERO continuous AnimationFrame loops!
		focused := focusSig == nil || focusSig.Peek()
		if !focused {
			eng.hasFrame = false
			eng.blinkActive = false
			eng.glanceActive = false
			eng.popActive = false
			eng.snapToStaticMood(mood, restProfile)
			eng.lastShape = iconID
			eng.lastColor = colorID
			if opts.Gaze != nil {
				opts.Gaze.resetSilent()
			}
			drawBot3DStatic(p, r, iconID, colorID, effDipSize, mood, 0, restProfile)
			return
		}
		if p.ReduceMotion() {
			eng.hasFrame = false
			eng.blinkActive = false
			eng.glanceActive = false
			eng.popActive = false
			eng.snapToStaticMood(mood, restProfile)
			eng.lastShape = iconID
			eng.lastColor = colorID
			// V5.10 §五: Under ReduceMotion, transient Completed/Error feedback shows static expression
			// for 600ms via a single RepaintAfter (zero AnimationFrame), then cleanly reverts to Idle.
			if opts.ForceMood == nil && (mood == BotMoodCompleted || mood == BotMoodError) && fbPulse.Seq != 0 {
				if eng.fbSeq != fbPulse.Seq {
					eng.fbSeq = fbPulse.Seq
					eng.fbStartNow = now
				}
				rmDur := model.ReduceMotionFeedbackDuration
				if !fbPulse.StartedAt.IsZero() && !fbPulse.Until.IsZero() {
					if pulseDur := fbPulse.Until.Sub(fbPulse.StartedAt); pulseDur > 0 && pulseDur < rmDur {
						rmDur = pulseDur
					}
				}
				rem := eng.fbStartNow.Add(rmDur).Sub(now)
				if !fbPulse.StartedAt.IsZero() {
					wallDelta := now.Sub(fbPulse.StartedAt)
					if wallDelta >= -time.Minute && wallDelta <= time.Hour {
						wallUntil := fbPulse.StartedAt.Add(rmDur)
						if !fbPulse.Until.IsZero() && fbPulse.Until.Before(wallUntil) {
							wallUntil = fbPulse.Until
						}
						if wallRem := wallUntil.Sub(now); wallRem < rem {
							rem = wallRem
						}
					}
				}
				if rem <= 0 {
					mood = BotMoodIdle
				} else {
					drawBot3DStatic(p, r, iconID, colorID, effDipSize, mood, 0, restProfile)
					p.RepaintAfter(rem + 16*time.Millisecond)
					return
				}
			}
			drawBot3DStatic(p, r, iconID, colorID, effDipSize, mood, 0, restProfile)
			return
		}

		// Detect shape/color change for 260ms elastic Q-bounce (V5.10 §四.3)
		if eng.lastShape == "" {
			eng.lastShape = iconID
			eng.lastColor = colorID
			if eng.popActive && eng.popStart.IsZero() {
				eng.popStart = now
			}
		} else if eng.lastShape != iconID || eng.lastColor != colorID {
			eng.lastShape = iconID
			eng.lastColor = colorID
			eng.popActive = true
			eng.popStart = now
			eng.popFromScale = 0.88
			eng.popPeakScale = 1.08
		}

		idleBlinkAllowed := allowBotAvatarIdleBlink(opts.Scene)

		// Track mood transition start time
		if !eng.hasMoodTime {
			// On cold mount in an already-active non-Idle mood, initialize springs directly to that
			// mood's static baseline so WaitingUser/Working does not whip from LookUpRight on frame 1.
			if mood != BotMoodIdle {
				eng.snapToStaticMood(mood, restProfile)
			}
			eng.lastMood = mood
			eng.moodStart = now
			eng.hasMoodTime = true
			eng.blinkActive = false
			eng.glanceActive = false
			eng.nextEventAt = time.Time{}
			if mood == BotMoodWaitingUser {
				eng.scheduleNextIdleEvent(now, true)
			} else if mood == BotMoodIdle && idleBlinkAllowed {
				eng.scheduleNextIdleEvent(now, false)
			}
		} else if eng.lastMood != mood {
			eng.lastMood = mood
			eng.moodStart = now
			eng.blinkActive = false
			eng.glanceActive = false
			eng.nextEventAt = time.Time{}
			if mood == BotMoodWaitingUser {
				eng.scheduleNextIdleEvent(now, true)
			} else if mood == BotMoodIdle && idleBlinkAllowed {
				eng.scheduleNextIdleEvent(now, false)
			}
		}

		// Compute dt for gaze & springs: on wake from static cache (!eng.hasFrame),
		// inject a real 1/60s step so hover tracking reacts immediately on frame 1 (zero dt=0 lag).
		var dt float32
		if eng.hasFrame {
			dt = float32(now.Sub(eng.lastFrame).Seconds())
			if dt < 0 {
				dt = 0
			} else if dt > 0.05 {
				dt = 0.05
			}
		} else {
			dt = 1.0 / 60.0
		}
		eng.lastFrame = now
		eng.hasFrame = true

		hovered, hasPointer, hoverTX, hoverTY := opts.Gaze.snapshot()
		hoverActive := hovered && hasPointer

		// Determine mood base animation parameters
		moodElapsed := float32(now.Sub(eng.moodStart).Seconds())
		if moodElapsed < 0 {
			moodElapsed = 0
		}
		if (mood == BotMoodCompleted || mood == BotMoodError) && !fbPulse.StartedAt.IsZero() {
			if pe := float32(now.Sub(fbPulse.StartedAt).Seconds()); pe >= 0 {
				moodElapsed = pe
			}
		}

		pose := defaultBot3DPose(iconID, colorID, dark, effDipSize, effCanvasSize)
		var moodGazeX, moodGazeY float32
		var moodYaw, moodPitch, moodRoll float32
		var moodSX, moodSY float32 = 1, 1
		var moodFloatY float32
		var targetTilt float32
		needsLiveLoop := false
		var repaintAfter time.Duration

		// Motion damping when actively tracking pointer: keep mood eyes + 50% motion amplitude (V5.10 §五.3)
		motionAmp := float32(1.0)
		if hoverActive {
			motionAmp = 0.5
		}

		switch mood {
		case BotMoodThinking:
			needsLiveLoop = true
			pose.EyeOpen = 0.68
			phase := float64(moodElapsed) * (2.0 * math.Pi / 1.1)
			sinP := float32(math.Sin(phase))
			moodSX = 1.0 + 0.028*sinP*motionAmp
			moodSY = 1.0 - 0.032*sinP*motionAmp
			moodPitch = 3.0 * sinP * motionAmp
			moodFloatY = -1.0 * float32(math.Cos(phase)) * motionAmp
			// Up-sideways contemplative gaze
			moodGazeX = 0.28 * float32(math.Sin(float64(moodElapsed)*0.9))
			moodGazeY = -0.32

		case BotMoodWorking:
			needsLiveLoop = true
			pose.EyeScaleH = 1.05
			scanPhase := float64(moodElapsed) * (2.0 * math.Pi / 1.4)
			nodPhase := float64(moodElapsed) * (2.0 * math.Pi / 0.75)
			sinScan := float32(math.Sin(scanPhase))
			sinNod := float32(math.Sin(nodPhase))
			moodGazeX = 0.45 * sinScan
			moodGazeY = 0.05 * sinNod
			moodYaw = 7.0 * sinScan * motionAmp
			moodPitch = (1.0 + 3.0*sinNod) * motionAmp
			moodFloatY = 0.6 * (1.0 + sinNod) * motionAmp

		case BotMoodWaitingUser:
			pose.EyeScaleW = 1.12
			pose.EyeScaleH = 1.02
			targetTilt = 9.0 // V5.10 §五.2: +9° curious Z-axis head tilt
			moodPitch = 4.0 * motionAmp
			// Gentle 4.5s blink in WaitingUser
			if !eng.blinkActive {
				if eng.nextEventAt.IsZero() {
					eng.scheduleNextIdleEvent(now, true)
				}
				if !now.Before(eng.nextEventAt) {
					eng.blinkActive = true
					eng.blinkStart = now
					eng.blinkDouble = false
				} else {
					repaintAfter = eng.nextEventAt.Sub(now)
				}
			}
			if eng.blinkActive {
				open, done := evalBlinkOpen(float32(now.Sub(eng.blinkStart).Seconds()), false)
				if done {
					eng.blinkActive = false
					eng.scheduleNextIdleEvent(now, true)
					repaintAfter = eng.nextEventAt.Sub(now)
				} else {
					pose.EyeOpen = open
					needsLiveLoop = true
				}
			}

		case BotMoodCompleted:
			pose.EyeMode = 1 // ^ ^ happy smile arcs
			if moodElapsed < 0.850 {
				needsLiveLoop = true
				t := moodElapsed / 0.850
				// Soft 3-stage joy bounce: scale 1.0 -> 1.06 -> 0.98 -> 1.0, pitch +8 -> -4 -> 0
				env := float32(math.Exp(float64(-3.2 * t)))
				osc := float32(math.Sin(float64(t * 2.0 * math.Pi)))
				b := 1.0 + 0.075*env*osc*motionAmp
				moodSX = b
				moodSY = b
				moodPitch = 10.0 * env * osc * motionAmp
			} else if !fbPulse.Until.IsZero() && now.Before(fbPulse.Until) {
				repaintAfter = fbPulse.Until.Sub(now) + 16*time.Millisecond
			}

		case BotMoodError:
			pose.EyeMode = 2 // ~50% half-lid gentle empathy
			if moodElapsed < 1.000 {
				needsLiveLoop = true
				t := moodElapsed / 1.000
				// 2-beat decaying gentle head shake: yaw ±6°
				env := float32(math.Exp(float64(-2.8 * t)))
				moodYaw = 7.2 * env * float32(math.Sin(float64(t*4.0*math.Pi))) * motionAmp
			} else if !fbPulse.Until.IsZero() && now.Before(fbPulse.Until) {
				repaintAfter = fbPulse.Until.Sub(now) + 16*time.Millisecond
			}

		default: // BotMoodIdle
			if idleBlinkAllowed {
				if !hoverActive && !eng.blinkActive {
					if eng.nextEventAt.IsZero() {
						eng.scheduleNextIdleEvent(now, false)
					}
					if !now.Before(eng.nextEventAt) {
						// V5.10 §四.2: Restrained natural blink ONLY (3.2-5.8s, 14% double-blink; zero random glance)
						eng.blinkActive = true
						eng.blinkStart = now
						eng.blinkDouble = eng.nextRand01() < 0.14
					} else {
						repaintAfter = eng.nextEventAt.Sub(now)
					}
				}
				if eng.blinkActive {
					open, done := evalBlinkOpen(float32(now.Sub(eng.blinkStart).Seconds()), eng.blinkDouble)
					if done {
						eng.blinkActive = false
						eng.scheduleNextIdleEvent(now, false)
						repaintAfter = eng.nextEventAt.Sub(now)
					} else {
						pose.EyeOpen = open
						needsLiveLoop = true
					}
				}
			} else {
				// Left sidebar & Inspector Hero Idle: 100% still, ZERO blink, ZERO glance, ZERO RepaintAfter timers!
				eng.blinkActive = false
				eng.glanceActive = false
				eng.nextEventAt = time.Time{}
			}
		}

		// Step unified state-aware orientation, tilt, and hover micro-roll springs (V2.17.2 R2):
		// Guarantees zero-jump continuity across hover-enter, hover-leave, and active-mood -> Idle transitions.
		orientSettled, tiltSettled := eng.stepOrientationSprings(
			restProfile,
			mood,
			hoverActive,
			hoverTX,
			hoverTY,
			moodGazeX,
			moodGazeY,
			moodYaw,
			moodPitch,
			targetTilt,
			dt,
		)
		if !orientSettled || !tiltSettled {
			needsLiveLoop = true
		}

		// Step Q-bounce pop animation (260ms)
		popScale := float32(1.0)
		if eng.popActive {
			ps, done := evalPopScale(float32(now.Sub(eng.popStart).Seconds()), eng.popFromScale, eng.popPeakScale)
			if done {
				eng.popActive = false
			} else {
				popScale = ps
				needsLiveLoop = true
			}
		}

		// Zero-CPU static cache fast path: when resting (Idle or settled WaitingUser), not actively hovered,
		// all springs settled at the current mood's baseline, no pop, no active blink -> blit cached ui.Canvas Bitmap!
		if !needsLiveLoop && !hoverActive && (mood == BotMoodIdle || mood == BotMoodWaitingUser) &&
			orientSettled && tiltSettled {
			eng.hasFrame = false
			drawBot3DStatic(p, r, iconID, colorID, effDipSize, mood, 0, restProfile)
			if repaintAfter > 0 {
				if mood == BotMoodIdle {
					bot3DIdleTimersScheduled.Add(1)
				}
				p.RepaintAfter(repaintAfter)
			}
			return
		}

		// Unified continuous pose composition (zero branch discontinuity across Live <-> Static handoff)
		pose = composeBot3DLivePose(
			pose,
			eng.gazeX, eng.gazeY, eng.yawNorm, eng.pitchNorm, eng.tiltDeg, eng.hoverRollDeg,
			moodRoll,
		)
		pose.ScaleX = moodSX * popScale
		pose.ScaleY = moodSY * popScale
		pose.FloatYDip = moodFloatY

		drawBot3DLive(p, r, vals, pose)
		if needsLiveLoop {
			// V5.10 §三.2: Hover tracking, hover-leave return, and return-to-rest MUST run at full 60fps;
			// 30fps throttling applies ONLY to non-hover background sidebar Thinking/Working loops.
			effFPS := maxFPS
			if (hoverActive || eng.hoverReturning || ((mood == BotMoodIdle || mood == BotMoodWaitingUser) && !orientSettled)) && effFPS < 60 {
				effFPS = 60
			}
			bot3DLastAnimFPS.Store(int32(effFPS))
			p.AnimationFrameRate(effFPS)
		} else {
			eng.hasFrame = false
			if repaintAfter > 0 {
				if mood == BotMoodIdle {
					bot3DIdleTimersScheduled.Add(1)
				}
				p.RepaintAfter(repaintAfter)
			}
		}
	})

	return box
}

// stepOrientationSprings advances the avatar's state-aware orientation, WaitingUser tilt, and hover
// micro-roll springs in one unified continuous pipeline.
//   - hoverActive == true: ultra-snappy 1st-order exponential follower (tau = 20ms, zero overshoot)
//   - hoverActive == false: critically damped return (tau = 32ms) toward the current mood's real
//     non-hover baseline (RestPoseLookUpRight/Center for Idle; active mood's base pose for non-Idle).
func (e *bot3DAnimEngine) stepOrientationSprings(
	restProfile BotAvatarRestProfile,
	mood BotAvatarMood,
	hoverActive bool,
	hoverTX, hoverTY float32,
	moodGazeX, moodGazeY, moodYaw, moodPitch, targetTilt float32,
	dt float32,
) (orientSettled, tiltSettled bool) {
	const (
		gazeHoverTau  float32 = 0.020
		gazeReturnTau float32 = 0.032
	)
	restGX, restGY, restYaw, restPitch := bot3DRestPoseParams(restProfile)

	var targetGX, targetGY, targetYawNorm, targetPitchNorm, targetHoverRoll float32
	if hoverActive {
		targetGX = clampF32(hoverTX+moodGazeX*0.35, -1, 1)
		targetGY = clampF32(hoverTY+moodGazeY*0.35, -1, 1)
		targetYawNorm = hoverTX + (moodYaw*0.5)/bot3DMaxYawDeg
		targetPitchNorm = -hoverTY + (moodPitch*0.5)/bot3DMaxPitchDeg
		refGX := float32(0)
		if mood == BotMoodIdle {
			refGX = restGX
		}
		targetHoverRoll = (hoverTX - refGX) * 4.0
		e.wasHoverActive = true
		e.hoverReturning = false
	} else {
		if e.wasHoverActive {
			e.wasHoverActive = false
			e.hoverReturning = true
		}
		if mood == BotMoodIdle {
			targetGX = restGX
			targetGY = restGY
			targetYawNorm = restYaw / bot3DMaxYawDeg
			targetPitchNorm = restPitch / bot3DMaxPitchDeg
		} else {
			targetGX = clampF32(moodGazeX, -1, 1)
			targetGY = clampF32(moodGazeY, -1, 1)
			targetYawNorm = moodYaw / bot3DMaxYawDeg
			targetPitchNorm = moodPitch / bot3DMaxPitchDeg
		}
		targetHoverRoll = 0
	}

	e.tiltDeg, e.tiltVel = stepCritSpring(e.tiltDeg, e.tiltVel, targetTilt, 0.045, dt)
	tiltSettled = springSettled(e.tiltDeg, e.tiltVel, targetTilt)

	if hoverActive {
		e.gazeX = stepExpFollow(e.gazeX, targetGX, gazeHoverTau, dt)
		e.gazeY = stepExpFollow(e.gazeY, targetGY, gazeHoverTau, dt)
		e.yawNorm = stepExpFollow(e.yawNorm, targetYawNorm, gazeHoverTau, dt)
		e.pitchNorm = stepExpFollow(e.pitchNorm, targetPitchNorm, gazeHoverTau, dt)
		e.hoverRollDeg = stepExpFollow(e.hoverRollDeg, targetHoverRoll, gazeHoverTau, dt)
		e.gazeVelX, e.gazeVelY, e.yawVel, e.pitchVel, e.hoverRollVel = 0, 0, 0, 0, 0
		orientSettled = float32(math.Abs(float64(e.gazeX-targetGX))) < 0.002 &&
			float32(math.Abs(float64(e.gazeY-targetGY))) < 0.002 &&
			float32(math.Abs(float64(e.yawNorm-targetYawNorm))) < 0.002 &&
			float32(math.Abs(float64(e.pitchNorm-targetPitchNorm))) < 0.002 &&
			float32(math.Abs(float64(e.hoverRollDeg-targetHoverRoll))) < 0.002
	} else {
		e.gazeX, e.gazeVelX = stepCritSpring(e.gazeX, e.gazeVelX, targetGX, gazeReturnTau, dt)
		e.gazeY, e.gazeVelY = stepCritSpring(e.gazeY, e.gazeVelY, targetGY, gazeReturnTau, dt)
		e.yawNorm, e.yawVel = stepCritSpring(e.yawNorm, e.yawVel, targetYawNorm, gazeReturnTau, dt)
		e.pitchNorm, e.pitchVel = stepCritSpring(e.pitchNorm, e.pitchVel, targetPitchNorm, gazeReturnTau, dt)
		e.hoverRollDeg, e.hoverRollVel = stepCritSpring(e.hoverRollDeg, e.hoverRollVel, targetHoverRoll, gazeReturnTau, dt)
		orientSettled = springSettled(e.gazeX, e.gazeVelX, targetGX) &&
			springSettled(e.gazeY, e.gazeVelY, targetGY) &&
			springSettled(e.yawNorm, e.yawVel, targetYawNorm) &&
			springSettled(e.pitchNorm, e.pitchVel, targetPitchNorm) &&
			springSettled(e.hoverRollDeg, e.hoverRollVel, targetHoverRoll)
		if orientSettled || ((mood == BotMoodWorking || mood == BotMoodThinking) &&
			float32(math.Abs(float64(e.yawNorm-targetYawNorm))) < 0.05 &&
			float32(math.Abs(float64(e.pitchNorm-targetPitchNorm))) < 0.05 &&
			float32(math.Abs(float64(e.hoverRollDeg))) < 0.1) {
			e.hoverReturning = false
		}
	}
	return orientSettled, tiltSettled
}

func composeBot3DLivePose(
	base bot3DPose,
	engGazeX, engGazeY, engYawNorm, engPitchNorm, engTiltDeg, engHoverRollDeg float32,
	moodRoll float32,
) bot3DPose {
	pose := base
	pose.GazeX = clampF32(engGazeX, -1, 1)
	pose.GazeY = clampF32(engGazeY, -1, 1)
	pose.YawDeg = engYawNorm * bot3DMaxYawDeg
	pose.PitchDeg = engPitchNorm * bot3DMaxPitchDeg
	pose.DynRollDeg = engTiltDeg + engHoverRollDeg + moodRoll
	return pose
}

func clampF32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
