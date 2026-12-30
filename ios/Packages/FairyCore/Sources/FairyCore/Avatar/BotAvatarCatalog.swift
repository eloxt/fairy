import Foundation

/// Pure sRGB color value (0.0...1.0) with zero UIKit/SwiftUI/AppKit dependencies.
public struct RGBColor: Sendable, Equatable, Hashable {
    public let r: Double
    public let g: Double
    public let b: Double
    public let hex: String

    public init(hex: String) {
        let normalized = hex.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        self.hex = normalized.hasPrefix("#") ? normalized : "#\(normalized)"
        let digits = self.hex.dropFirst()
        if digits.count == 6, let value = UInt32(digits, radix: 16) {
            self.r = Double((value >> 16) & 0xFF) / 255.0
            self.g = Double((value >> 8) & 0xFF) / 255.0
            self.b = Double(value & 0xFF) / 255.0
        } else {
            self.r = 0
            self.g = 0
            self.b = 0
        }
    }
}

public enum BotAvatarColorMode: String, Sendable, Codable, Equatable, Hashable {
    case light
    case dark
}

/// 14 3D bot avatar shapes in exact Desktop `2x7` grid order (`desktop/bot_avatar_3d.go`).
public enum BotAvatarShape: String, CaseIterable, Sendable, Codable, Equatable, Hashable {
    case blob
    case cloud
    case square
    case sparkle
    case clover
    case heart
    case flower
    case teardrop
    case tablet
    case wedge
    case house
    case star
    case hex
    case gem

    public static let `default`: BotAvatarShape = .clover

    public var displayName: String {
        switch self {
        case .blob: return "柔豆"
        case .cloud: return "云朵"
        case .square: return "方块"
        case .sparkle: return "闪星"
        case .clover: return "四叶草"
        case .heart: return "爱心"
        case .flower: return "花瓣"
        case .teardrop: return "水滴"
        case .tablet: return "胶囊"
        case .wedge: return "饭团"
        case .house: return "小屋"
        case .star: return "六角星"
        case .hex: return "六边形"
        case .gem: return "菱钻"
        }
    }

    /// Resting CCW Z-axis roll angle in degrees (`desktop/bot_avatar_3d.go` V2.17.2 `bot3DShapePresets`).
    public var restRollDegrees: Double {
        switch self {
        case .blob: return -22
        case .cloud: return -15
        case .square: return -16
        case .sparkle: return -15
        case .clover: return -15
        case .heart: return -15
        case .flower: return -15
        case .teardrop: return -15
        case .tablet: return -15
        case .wedge: return -15
        case .house: return -15
        case .star: return -16
        case .hex: return -15
        case .gem: return -20
        }
    }

    /// Local-space normalized eye center X offset (`desktop/bot_avatar_3d.go`).
    public var eyeOffsetX: Double {
        switch self {
        case .wedge: return -0.02
        default: return 0
        }
    }

    /// Local-space normalized eye center Y offset (`desktop/bot_avatar_3d.go`).
    public var eyeOffsetY: Double {
        switch self {
        case .cloud: return 0.05
        case .heart: return -0.02
        case .teardrop: return 0.06
        case .wedge: return 0.05
        case .house: return 0.05
        case .gem: return 0.01
        default: return 0
        }
    }

    /// Per-shape multiplier for 3D spherical gaze perspective shear (`desktop/bot_avatar_3d.go` V2.17.2).
    /// Wedge uses `1.55` to adapt eye orientation to its steeper upper facet.
    public var eyeShearFactor: Double {
        switch self {
        case .wedge: return 1.55
        default: return 1.0
        }
    }

    /// Normalizes wire `avatar_icon` strings (including legacy V1/V2 icon aliases) 1:1 with `shared/protocol/bot.go`.
    public static func normalize(_ raw: String) -> BotAvatarShape {
        let key = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if let direct = BotAvatarShape(rawValue: key) {
            return direct
        }
        switch key {
        case "spark", "sparkles": return .clover
        case "terminal": return .square
        case "feather": return .flower
        case "book": return .teardrop
        case "compass": return .sparkle
        case "bolt": return .star
        case "coffee": return .blob
        case "bulb": return .cloud
        case "globe": return .tablet
        case "calendar": return .house
        case "chart": return .hex
        case "wallet": return .wedge
        case "plane": return .cloud
        case "music": return .star
        case "briefcase": return .gem
        default: return .default
        }
    }
}

/// 11 bot color preset IDs in exact Desktop/iOS picker order.
public enum BotAvatarColorID: String, CaseIterable, Sendable, Codable, Equatable, Hashable {
    case graphite
    case caramel
    case coral
    case orange
    case amber
    case emerald
    case teal
    case sky
    case violet
    case rose
    case slate

    public static let `default`: BotAvatarColorID = .graphite

    /// Colors eligible for random new-bot assignment (strictly excludes `.graphite`).
    public static let randomNewBotPool: [BotAvatarColorID] = allCases.filter { $0 != .graphite }

    public static func normalize(_ raw: String) -> BotAvatarColorID {
        let key = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if let direct = BotAvatarColorID(rawValue: key) {
            return direct
        }
        switch key {
        case "#000000", "#171717", "#181818", "#303030", "#1c1c1e", "#3a3a42", "#e5e5e5", "#e5e5ea", "#ffffff", "black", "charcoal":
            return .graphite
        case "#966748", "#9a6537", "#c88b57", "#8f5d32", "#a06b39", "#a16b39", "brown":
            return .caramel
        case "#dc3b4b", "#e53945", "#ff5c66", "#d1323e", "#fb2b3e", "#fc2c3e", "#d9303c", "#c62834", "red":
            return .coral
        case "#df7216", "#e86412", "#ff8438", "#cc5710", "#fd690f", "#f9670e", "#c94f08", "#b84706":
            return .orange
        case "#d9840b", "#f5ad31", "#b86e08", "#f59312", "#f69412", "#a96300", "#9c5b00", "yellow", "gold":
            return .amber
        case "#169a56", "#2ac774", "#158b4e", "#14c16f", "#14c370", "#12854a", "#0f7641", "green":
            return .emerald
        case "#12a164", "#0f9b8e", "#25c4b5", "#0e8a7e", "#13b7a2", "#13b8a3", "#0b8277", "#097268", "cyan":
            return .teal
        case "#1d84ff", "#4da3ff", "#1973e0", "#1e86fc", "#1884fc", "#1472e6", "#1266d0", "blue":
            return .sky
        case "#7356e8", "#7b5ce8", "#9e82ff", "#6d4ed9", "#8f59f9", "#905afb", "purple", "indigo":
            return .violet
        case "#df2e88", "#ff5ca8", "#c82678", "#f93498", "#fb3499", "#d4267e", "#be1f6e", "pink":
            return .rose
        case "#737373", "#a3a3a3", "#525252", "#6b7280", "#a1a6b3", "#4b515c", "#959595", "gray", "grey":
            return .slate
        default:
            return .default
        }
    }
}

/// 3D Avatar high-chroma front/eye color channel (exact 1:1 from `desktop/bot_avatar_3d.go`).
/// NEVER mix with `UserBubblePaletteV55`.
public struct Bot3DColorToken: Sendable, Equatable, Hashable {
    public let frontHex: String
    public let eyeHex: String
    public let frontRGB: RGBColor
    public let eyeRGB: RGBColor

    public init(frontHex: String, eyeHex: String) {
        self.frontHex = frontHex
        self.eyeHex = eyeHex
        self.frontRGB = RGBColor(hex: frontHex)
        self.eyeRGB = RGBColor(hex: eyeHex)
    }
}

public enum Bot3DPalette {
    public static func token(for color: BotAvatarColorID, mode: BotAvatarColorMode) -> Bot3DColorToken {
        switch (color, mode) {
        case (.graphite, .light): return Bot3DColorToken(frontHex: "#000000", eyeHex: "#FFFFFF")
        case (.graphite, .dark): return Bot3DColorToken(frontHex: "#FFFFFF", eyeHex: "#181818")
        case (.caramel, .light): return Bot3DColorToken(frontHex: "#A06B39", eyeHex: "#FFFFFF")
        case (.caramel, .dark): return Bot3DColorToken(frontHex: "#A16B39", eyeHex: "#FFFFFF")
        case (.coral, .light): return Bot3DColorToken(frontHex: "#FB2B3E", eyeHex: "#FFFFFF")
        case (.coral, .dark): return Bot3DColorToken(frontHex: "#FC2C3E", eyeHex: "#FFFFFF")
        case (.orange, .light): return Bot3DColorToken(frontHex: "#FD690F", eyeHex: "#FFFFFF")
        case (.orange, .dark): return Bot3DColorToken(frontHex: "#F9670E", eyeHex: "#FFFFFF")
        case (.amber, .light): return Bot3DColorToken(frontHex: "#F59312", eyeHex: "#FFFFFF")
        case (.amber, .dark): return Bot3DColorToken(frontHex: "#F69412", eyeHex: "#FFFFFF")
        case (.emerald, .light): return Bot3DColorToken(frontHex: "#14C16F", eyeHex: "#FFFFFF")
        case (.emerald, .dark): return Bot3DColorToken(frontHex: "#14C370", eyeHex: "#FFFFFF")
        case (.teal, .light): return Bot3DColorToken(frontHex: "#13B7A2", eyeHex: "#FFFFFF")
        case (.teal, .dark): return Bot3DColorToken(frontHex: "#13B8A3", eyeHex: "#FFFFFF")
        case (.sky, .light): return Bot3DColorToken(frontHex: "#1E86FC", eyeHex: "#FFFFFF")
        case (.sky, .dark): return Bot3DColorToken(frontHex: "#1884FC", eyeHex: "#FFFFFF")
        case (.violet, .light): return Bot3DColorToken(frontHex: "#8F59F9", eyeHex: "#FFFFFF")
        case (.violet, .dark): return Bot3DColorToken(frontHex: "#905AFB", eyeHex: "#FFFFFF")
        case (.rose, .light): return Bot3DColorToken(frontHex: "#F93498", eyeHex: "#FFFFFF")
        case (.rose, .dark): return Bot3DColorToken(frontHex: "#FB3499", eyeHex: "#FFFFFF")
        case (.slate, .light): return Bot3DColorToken(frontHex: "#959595", eyeHex: "#FFFFFF")
        case (.slate, .dark): return Bot3DColorToken(frontHex: "#959595", eyeHex: "#FFFFFF")
        }
    }
}

/// V5.5 User Bubble WCAG AA color channel (`fairy-desktop-color-tokens-v5-5.md`).
/// Strictly isolated from `Bot3DPalette`.
public struct UserBubbleColorToken: Sendable, Equatable, Hashable {
    public let backgroundHex: String
    public let foregroundHex: String
    public let backgroundRGB: RGBColor
    public let foregroundRGB: RGBColor

    public init(backgroundHex: String, foregroundHex: String) {
        self.backgroundHex = backgroundHex
        self.foregroundHex = foregroundHex
        self.backgroundRGB = RGBColor(hex: backgroundHex)
        self.foregroundRGB = RGBColor(hex: foregroundHex)
    }
}

public enum UserBubblePaletteV55 {
    public static func token(for color: BotAvatarColorID, mode: BotAvatarColorMode) -> UserBubbleColorToken {
        switch (color, mode) {
        case (.graphite, .light): return UserBubbleColorToken(backgroundHex: "#171717", foregroundHex: "#FFFFFF")
        case (.graphite, .dark): return UserBubbleColorToken(backgroundHex: "#303030", foregroundHex: "#F2F2F2")
        case (.caramel, .light): return UserBubbleColorToken(backgroundHex: "#9A6537", foregroundHex: "#FFFFFF")
        case (.caramel, .dark): return UserBubbleColorToken(backgroundHex: "#8F5D32", foregroundHex: "#FFFFFF")
        case (.coral, .light): return UserBubbleColorToken(backgroundHex: "#D9303C", foregroundHex: "#FFFFFF")
        case (.coral, .dark): return UserBubbleColorToken(backgroundHex: "#C62834", foregroundHex: "#FFFFFF")
        case (.orange, .light): return UserBubbleColorToken(backgroundHex: "#C94F08", foregroundHex: "#FFFFFF")
        case (.orange, .dark): return UserBubbleColorToken(backgroundHex: "#B84706", foregroundHex: "#FFFFFF")
        case (.amber, .light): return UserBubbleColorToken(backgroundHex: "#A96300", foregroundHex: "#FFFFFF")
        case (.amber, .dark): return UserBubbleColorToken(backgroundHex: "#9C5B00", foregroundHex: "#FFFFFF")
        case (.emerald, .light): return UserBubbleColorToken(backgroundHex: "#12854A", foregroundHex: "#FFFFFF")
        case (.emerald, .dark): return UserBubbleColorToken(backgroundHex: "#0F7641", foregroundHex: "#FFFFFF")
        case (.teal, .light): return UserBubbleColorToken(backgroundHex: "#0B8277", foregroundHex: "#FFFFFF")
        case (.teal, .dark): return UserBubbleColorToken(backgroundHex: "#097268", foregroundHex: "#FFFFFF")
        case (.sky, .light): return UserBubbleColorToken(backgroundHex: "#1472E6", foregroundHex: "#FFFFFF")
        case (.sky, .dark): return UserBubbleColorToken(backgroundHex: "#1266D0", foregroundHex: "#FFFFFF")
        case (.violet, .light): return UserBubbleColorToken(backgroundHex: "#7B5CE8", foregroundHex: "#FFFFFF")
        case (.violet, .dark): return UserBubbleColorToken(backgroundHex: "#6D4ED9", foregroundHex: "#FFFFFF")
        case (.rose, .light): return UserBubbleColorToken(backgroundHex: "#D4267E", foregroundHex: "#FFFFFF")
        case (.rose, .dark): return UserBubbleColorToken(backgroundHex: "#BE1F6E", foregroundHex: "#FFFFFF")
        case (.slate, .light): return UserBubbleColorToken(backgroundHex: "#737373", foregroundHex: "#FFFFFF")
        case (.slate, .dark): return UserBubbleColorToken(backgroundHex: "#525252", foregroundHex: "#FFFFFF")
        }
    }
}

public struct BotAvatarAppearance: Sendable, Equatable, Hashable {
    public let shape: BotAvatarShape
    public let color: BotAvatarColorID

    public init(shape: BotAvatarShape, color: BotAvatarColorID) {
        self.shape = shape
        self.color = color
    }
}

public enum BotAvatarCatalog {
    /// Picks a random appearance for a newly created bot. Never selects `.graphite`.
    public static func randomNewBotAppearance(
        avoiding previous: BotAvatarAppearance? = nil
    ) -> BotAvatarAppearance {
        var rng = SystemRandomNumberGenerator()
        return randomNewBotAppearance(avoiding: previous, using: &rng)
    }

    public static func randomNewBotAppearance<G: RandomNumberGenerator>(
        avoiding previous: BotAvatarAppearance? = nil,
        using generator: inout G
    ) -> BotAvatarAppearance {
        let shapePool = BotAvatarShape.allCases.filter { $0 != previous?.shape }
        let colorPool = BotAvatarColorID.randomNewBotPool.filter { $0 != previous?.color }
        let shape = (shapePool.isEmpty ? BotAvatarShape.allCases : shapePool).randomElement(using: &generator) ?? .default
        let color = (colorPool.isEmpty ? BotAvatarColorID.randomNewBotPool : colorPool).randomElement(using: &generator) ?? .sky
        return BotAvatarAppearance(shape: shape, color: color)
    }
}
