import Foundation

/// Aligns 1:1 with `shared/protocol/bot.go`.
public struct BotDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let userID: String
    public let name: String
    public let avatarIcon: String
    public let avatarColor: String
    public let sectionID: String?
    public let sortOrder: Int
    public let pinnedOrder: Int
    public let isPinned: Bool
    public let isDefault: Bool
    public let allowClientTools: Bool
    public let lastMessageSeq: Int64
    public let lastMessageAt: Date?
    public let lastMessagePreview: String
    public let lastReadSeq: Int64
    public let unreadCount: Int64
    public let activeRunID: String?
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case userID = "user_id"
        case name
        case avatarIcon = "avatar_icon"
        case avatarColor = "avatar_color"
        case sectionID = "section_id"
        case sortOrder = "sort_order"
        case pinnedOrder = "pinned_order"
        case isPinned = "is_pinned"
        case isDefault = "is_default"
        case allowClientTools = "allow_client_tools"
        case lastMessageSeq = "last_message_seq"
        case lastMessageAt = "last_message_at"
        case lastMessagePreview = "last_message_preview"
        case lastReadSeq = "last_read_seq"
        case unreadCount = "unread_count"
        case activeRunID = "active_run_id"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(
        id: String,
        userID: String,
        name: String,
        avatarIcon: String = "clover",
        avatarColor: String = "graphite",
        sectionID: String? = nil,
        sortOrder: Int = 0,
        pinnedOrder: Int = 0,
        isPinned: Bool = false,
        isDefault: Bool = false,
        allowClientTools: Bool = true,
        lastMessageSeq: Int64 = 0,
        lastMessageAt: Date? = nil,
        lastMessagePreview: String = "",
        lastReadSeq: Int64 = 0,
        unreadCount: Int64 = 0,
        activeRunID: String? = nil,
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.userID = userID
        self.name = name
        self.avatarIcon = avatarIcon
        self.avatarColor = avatarColor
        self.sectionID = sectionID
        self.sortOrder = sortOrder
        self.pinnedOrder = pinnedOrder
        self.isPinned = isPinned
        self.isDefault = isDefault
        self.allowClientTools = allowClientTools
        self.lastMessageSeq = lastMessageSeq
        self.lastMessageAt = lastMessageAt
        self.lastMessagePreview = lastMessagePreview
        self.lastReadSeq = lastReadSeq
        self.unreadCount = unreadCount
        self.activeRunID = activeRunID
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }

    /// Normalized 3D avatar shape derived from wire `avatar_icon`.
    public var normalizedShape: BotAvatarShape {
        BotAvatarShape.normalize(avatarIcon)
    }

    /// Normalized 11-color preset ID derived from wire `avatar_color`.
    public var normalizedColor: BotAvatarColorID {
        BotAvatarColorID.normalize(avatarColor)
    }
}

public struct CreateBotRequest: Sendable, Codable, Equatable {
    public let name: String
    public let avatarIcon: String?
    public let avatarColor: String?

    enum CodingKeys: String, CodingKey {
        case name
        case avatarIcon = "avatar_icon"
        case avatarColor = "avatar_color"
    }

    public init(name: String, avatarIcon: String? = nil, avatarColor: String? = nil) {
        self.name = name
        self.avatarIcon = avatarIcon
        self.avatarColor = avatarColor
    }
}

public struct UpdateBotRequest: Sendable, Codable, Equatable {
    public let name: String?
    public let avatarIcon: String?
    public let avatarColor: String?
    public let isPinned: Bool?
    public let sectionID: String?
    public let clearSection: Bool?
    public let sortOrder: Int?
    public let pinnedOrder: Int?
    public let allowClientTools: Bool?

    enum CodingKeys: String, CodingKey {
        case name
        case avatarIcon = "avatar_icon"
        case avatarColor = "avatar_color"
        case isPinned = "is_pinned"
        case sectionID = "section_id"
        case clearSection = "clear_section"
        case sortOrder = "sort_order"
        case pinnedOrder = "pinned_order"
        case allowClientTools = "allow_client_tools"
    }

    public init(
        name: String? = nil,
        avatarIcon: String? = nil,
        avatarColor: String? = nil,
        isPinned: Bool? = nil,
        sectionID: String? = nil,
        clearSection: Bool? = nil,
        sortOrder: Int? = nil,
        pinnedOrder: Int? = nil,
        allowClientTools: Bool? = nil
    ) {
        self.name = name
        self.avatarIcon = avatarIcon
        self.avatarColor = avatarColor
        self.isPinned = isPinned
        self.sectionID = sectionID
        self.clearSection = clearSection
        self.sortOrder = sortOrder
        self.pinnedOrder = pinnedOrder
        self.allowClientTools = allowClientTools
    }
}

public struct ListBotsResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var bots: [BotDTO]

    public init(bots: [BotDTO] = []) {
        self._bots = NullSafeArray(wrappedValue: bots)
    }
}

public struct MarkBotReadRequest: Sendable, Codable, Equatable {
    public let lastReadSeq: Int64

    enum CodingKeys: String, CodingKey {
        case lastReadSeq = "last_read_seq"
    }

    public init(lastReadSeq: Int64) {
        self.lastReadSeq = lastReadSeq
    }
}

public struct BotSectionDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let userID: String?
    public let name: String
    public let sortOrder: Int
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case userID = "user_id"
        case name
        case sortOrder = "sort_order"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(
        id: String,
        userID: String? = nil,
        name: String,
        sortOrder: Int = 0,
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.userID = userID
        self.name = name
        self.sortOrder = sortOrder
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }
}

public struct CreateBotSectionRequest: Sendable, Codable, Equatable {
    public let name: String

    public init(name: String) {
        self.name = name
    }
}

public struct UpdateBotSectionRequest: Sendable, Codable, Equatable {
    public let name: String?
    public let sortOrder: Int?

    enum CodingKeys: String, CodingKey {
        case name
        case sortOrder = "sort_order"
    }

    public init(name: String? = nil, sortOrder: Int? = nil) {
        self.name = name
        self.sortOrder = sortOrder
    }
}

public struct ReorderBotSectionsRequest: Sendable, Codable, Equatable {
    @NullSafeArray public var sectionIDs: [String]

    enum CodingKeys: String, CodingKey {
        case sectionIDs = "section_ids"
    }

    public init(sectionIDs: [String] = []) {
        self._sectionIDs = NullSafeArray(wrappedValue: sectionIDs)
    }
}

public struct ListBotSectionsResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var sections: [BotSectionDTO]

    public init(sections: [BotSectionDTO] = []) {
        self._sections = NullSafeArray(wrappedValue: sections)
    }
}

public struct DeleteBotSectionResponse: Sendable, Codable, Equatable {
    public let deleted: Bool
    public let sectionID: String
    public let ungroupedBotIDs: [String]?

    enum CodingKeys: String, CodingKey {
        case deleted
        case sectionID = "section_id"
        case ungroupedBotIDs = "ungrouped_bot_ids"
    }

    public init(deleted: Bool, sectionID: String, ungroupedBotIDs: [String]? = nil) {
        self.deleted = deleted
        self.sectionID = sectionID
        self.ungroupedBotIDs = ungroupedBotIDs
    }
}

public struct OrganizeBotRequest: Sendable, Codable, Equatable {
    public let isPinned: Bool?
    public let sectionID: String?
    public let clearSection: Bool?
    public let targetIndex: Int?
    public let orderedBotIDs: [String]?

    enum CodingKeys: String, CodingKey {
        case isPinned = "is_pinned"
        case sectionID = "section_id"
        case clearSection = "clear_section"
        case targetIndex = "target_index"
        case orderedBotIDs = "ordered_bot_ids"
    }

    public init(
        isPinned: Bool? = nil,
        sectionID: String? = nil,
        clearSection: Bool? = nil,
        targetIndex: Int? = nil,
        orderedBotIDs: [String]? = nil
    ) {
        self.isPinned = isPinned
        self.sectionID = sectionID
        self.clearSection = clearSection
        self.targetIndex = targetIndex
        self.orderedBotIDs = orderedBotIDs
    }
}

public struct OrganizeBotResponse: Sendable, Codable, Equatable {
    public let bot: BotDTO
    @NullSafeArray public var bots: [BotDTO]

    public init(bot: BotDTO, bots: [BotDTO] = []) {
        self.bot = bot
        self._bots = NullSafeArray(wrappedValue: bots)
    }
}
