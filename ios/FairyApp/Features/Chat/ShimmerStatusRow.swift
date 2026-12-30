import FairyCore
import QuartzCore
import SwiftUI
import UIKit

/// Tail streaming status row combining a `28pt` live 3D Bot avatar (`slot: .shimmerTail`)
/// with a Core Animation `CAGradientLayer` shimmer label (`2.0s` period, 30–60Hz, zero `TimelineView`).
public struct ShimmerStatusRow: View {
    public let bot: BotDTO
    public let statusText: String
    public let signals: BotAvatarMoodSignals

    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    public init(bot: BotDTO, statusText: String, signals: BotAvatarMoodSignals) {
        self.bot = bot
        self.statusText = statusText
        self.signals = signals
    }

    public var body: some View {
        HStack(alignment: .center, spacing: 8) {
            BotAvatarView(
                bot: bot,
                size: 28,
                canvasSize: 32,
                slot: .shimmerTail,
                signals: signals
            )

            if reduceMotion {
                Text(statusText)
                    .font(.system(size: 13.5, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
                    .lineLimit(1)
            } else {
                CAGradientShimmerText(text: statusText)
                    .frame(height: 22)
                    .allowsHitTesting(false)
            }

            Spacer(minLength: 0)
        }
        .padding(.vertical, 4)
        .accessibilityElement(children: .combine)
        .accessibilityLabel(statusText)
    }
}

/// Core Animation `CAGradientLayer` luminance sweep mask (`2.0s` cycle, `30–60Hz` frame rate hint).
/// Strictly avoids SwiftUI `TimelineView` to keep CPU/battery near-zero during long streaming runs.
private struct CAGradientShimmerText: UIViewRepresentable {
    let text: String

    func makeUIView(context: Context) -> ShimmerLabelView {
        let view = ShimmerLabelView()
        view.setText(text)
        return view
    }

    func updateUIView(_ uiView: ShimmerLabelView, context: Context) {
        uiView.setText(text)
    }
}

private final class ShimmerLabelView: UIView {
    private let baseLabel = UILabel()
    private let highlightLabel = UILabel()
    private let maskLayer = CAGradientLayer()

    override init(frame: CGRect) {
        super.init(frame: frame)
        isUserInteractionEnabled = false
        backgroundColor = .clear

        let font = UIFont.systemFont(ofSize: 13.5, weight: .medium)
        baseLabel.font = font
        baseLabel.textColor = MonochromeTokens.inkMutedUI
        baseLabel.lineBreakMode = .byTruncatingTail
        addSubview(baseLabel)

        highlightLabel.font = font
        highlightLabel.textColor = MonochromeTokens.inkPrimaryUI
        highlightLabel.lineBreakMode = .byTruncatingTail
        addSubview(highlightLabel)

        maskLayer.startPoint = CGPoint(x: 0.0, y: 0.5)
        maskLayer.endPoint = CGPoint(x: 1.0, y: 0.5)
        maskLayer.colors = [
            UIColor.clear.cgColor,
            UIColor.white.cgColor,
            UIColor.clear.cgColor,
        ]
        maskLayer.locations = [0.0, 0.5, 1.0]
        highlightLabel.layer.mask = maskLayer
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    func setText(_ text: String) {
        guard baseLabel.text != text else { return }
        baseLabel.text = text
        highlightLabel.text = text
        invalidateIntrinsicContentSize()
        setNeedsLayout()
    }

    override var intrinsicContentSize: CGSize {
        let size = baseLabel.intrinsicContentSize
        return CGSize(width: min(size.width, 280), height: max(20, ceil(size.height)))
    }

    override func layoutSubviews() {
        super.layoutSubviews()
        baseLabel.frame = bounds
        highlightLabel.frame = bounds
        let bandWidth = max(bounds.width * 0.55, 64)
        maskLayer.frame = CGRect(x: -bandWidth, y: 0, width: bandWidth, height: bounds.height)
        installSweepAnimationIfNeeded(bandWidth: bandWidth)
    }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        if window == nil {
            maskLayer.removeAnimation(forKey: "fairy.shimmer.sweep")
        } else {
            setNeedsLayout()
        }
    }

    private func installSweepAnimationIfNeeded(bandWidth: CGFloat) {
        guard window != nil, bounds.width > 1 else { return }
        let anim = CABasicAnimation(keyPath: "position.x")
        anim.fromValue = -bandWidth * 0.5
        anim.toValue = bounds.width + bandWidth * 0.5
        anim.duration = 2.0
        anim.repeatCount = .infinity
        anim.isRemovedOnCompletion = false
        anim.preferredFrameRateRange = CAFrameRateRange(minimum: 30, maximum: 60, preferred: 60)
        maskLayer.add(anim, forKey: "fairy.shimmer.sweep")
    }
}
