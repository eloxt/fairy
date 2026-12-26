//go:build !darwin && !windows

package quickchat

import "context"

// NewNativeProber creates a graceful no-op prober for platforms without native window probing.
func NewNativeProber() Prober {
	return noopProber{}
}

type noopProber struct{}

func (noopProber) ProbeFrontmost(_ context.Context) FrontContext {
	return FrontContext{AccessibilityGranted: true}
}

func (noopProber) CheckAccessibility() AccessibilityStatus {
	return AccessibilityStatus{Supported: false, Granted: true}
}

func (noopProber) OpenAccessibilitySettings() error {
	return nil
}

func (noopProber) RestoreForegroundWindow(_ uintptr) {}
