import Foundation

// `stormo chat` and `stormo conversations` (docs/api.md). Titles, previews and messages are client
// data: the app keeps them in memory only.

/// One row of `conversations <agent>`.
public struct Conversation: Codable, Sendable, Equatable, Identifiable {
    public var id: String
    public var title: String?
    public var source: String?
    public var preview: String?
    public var startedAt: String?
    public var lastActive: String?
    public var messages: Int
    public var ended: Bool
    /// The agent folded older turns into a summary (automatic compaction).
    public var compacted: Bool?
    /// Flagged: the conversation took in something its agent must not obey, until the owner trusts
    /// it (`conversations trust`). Absent from an older stormo: not flagged.
    public var marked: Bool?
    /// What flagged it is not among its messages, so only a person can clear it (the agent's own
    /// screening never does).
    public var markedOutside: Bool?
    /// The first reason it was flagged, when one was recorded (often none for markedOutside).
    public var why: String?
    /// Where it happens (docs/api.md: direct, swarm, whatsapp, slack, schedule, …). Absent from an
    /// older stormo: told from the source alone.
    public var channel: String?

    public init(id: String, title: String? = nil, source: String? = "api_server", preview: String? = nil,
                startedAt: String? = nil, lastActive: String? = nil, messages: Int = 0, ended: Bool = false,
                marked: Bool? = nil, markedOutside: Bool? = nil, why: String? = nil, channel: String? = nil) {
        self.id = id; self.title = title; self.source = source; self.preview = preview
        self.startedAt = startedAt; self.lastActive = lastActive; self.messages = messages; self.ended = ended
        self.marked = marked; self.markedOutside = markedOutside; self.why = why; self.channel = channel
    }

    /// Where it happens: the CLI's channel, else (an older stormo) its source.
    public var place: ChatPlace {
        if let channel, !channel.isEmpty { return ChatPlace(channel) }
        switch source {
        case nil, "api_server": return .direct
        case "cron": return .schedule
        case let s?: return ChatPlace(s)
        }
    }

    /// The owner's own, started through the engine's API (stormo, this app): the ones the app can
    /// talk in. A Slack thread's, a WhatsApp chat's, a swarm thread's or a schedule's belongs to
    /// that channel.
    public var isDirect: Bool { place == .direct }

    public var displayTitle: String {
        if let t = title?.trimmingCharacters(in: .whitespacesAndNewlines), !t.isEmpty { return t }
        if let p = preview?.trimmingCharacters(in: .whitespacesAndNewlines), !p.isEmpty { return p }
        return "New conversation"
    }

    public var sourceLabel: String { place.label }

    public var activeDate: Date? { (lastActive ?? startedAt).flatMap(Date.init(chatTime:)) }

    // MARK: Flag

    public var isFlagged: Bool { marked == true || markedOutside == true }

    /// Only a person can clear the flag.
    public var waitsForPerson: Bool { markedOutside == true }

    /// The flag as the list shows it; nil when not flagged.
    public var flagLabel: String? {
        guard isFlagged else { return nil }
        return waitsForPerson ? "Waiting for you" : "Flagged"
    }

    /// The reason given, trimmed; nil when none was.
    public var flagReason: String? {
        guard let w = why?.trimmingCharacters(in: .whitespacesAndNewlines), !w.isEmpty else { return nil }
        return w
    }

    /// The flag's tooltip: the reason it was flagged, else what flags a conversation.
    public var flagHelp: String {
        let reason = flagReason.map { Self.sentence("Flagged for: \($0)") }
        if waitsForPerson {
            return (reason.map { $0 + " " } ?? "Flagged for something outside its messages. ") + "Only you can clear it."
        }
        return reason ?? "Flagged: it took in something from outside that the agent must not act on."
    }

    /// What the owner reads before trusting it.
    public func trustExplanation(agent: String) -> String {
        var parts: [String] = []
        if let reason = flagReason { parts.append(Self.sentence("Flagged for: \(reason)")) }
        if waitsForPerson {
            parts.append("What flagged it is outside its messages, so \(agent) cannot clear it on its own: it waits for you.")
        } else if parts.isEmpty {
            parts.append("It took in something from outside that \(agent) must not act on.")
        }
        parts.append("Trusting clears the flag. Anything new from outside flags it again.")
        return parts.joined(separator: "\n\n")
    }

    private static func sentence(_ s: String) -> String {
        guard let last = s.last, !".!?…".contains(last) else { return s }
        return s + "."
    }
}

/// Where a conversation happens (Conversation.place).
public enum ChatPlace: Hashable, Sendable, CaseIterable {
    /// The owner's own, from stormo or this app.
    case direct
    /// Agents talking among themselves (the core's bus).
    case swarm
    case whatsapp, slack, telegram
    /// A scheduled job's run.
    case schedule
    /// A oneshot, or a source this app does not know.
    case other

    public static let allCases: [ChatPlace] = [.direct, .whatsapp, .slack, .telegram, .swarm, .schedule, .other]

    public init(_ channel: String) {
        self = switch channel {
        case "direct", "api_server": .direct
        case "swarm": .swarm
        case "whatsapp": .whatsapp
        case "slack": .slack
        case "telegram": .telegram
        case "schedule", "cron": .schedule
        default: .other
        }
    }

    public var label: String {
        switch self {
        case .direct: "Direct"
        case .swarm: "Between agents"
        case .whatsapp: "WhatsApp"
        case .slack: "Slack"
        case .telegram: "Telegram"
        case .schedule: "Scheduled"
        case .other: "Other"
        }
    }

    public var symbol: String {
        switch self {
        case .direct: "bubble.left"
        case .swarm: "person.2"
        case .whatsapp: "phone.bubble"
        case .slack: "number"
        case .telegram: "paperplane"
        case .schedule: "clock"
        case .other: "antenna.radiowaves.left.and.right"
        }
    }
}

public struct ConversationsResult: Codable, Sendable, Equatable {
    public var agent: String
    public var conversations: [Conversation]
}

/// One visible transcript row.
public struct ChatMessage: Codable, Sendable, Equatable, Identifiable {
    /// The engine's row id; a row without one gets a stable one from its transcript (Transcript).
    public var id: String
    public var role: String
    public var kind: String
    public var content: String
    public var at: String?
    public var tools: [String]?
    public var tool: String?
    /// Who wrote a user row when it was not the person: `follow_up` (docs/api.md). Nil otherwise.
    public var source: String?

    enum CodingKeys: String, CodingKey { case id, role, kind, content, at, tools, tool, source }

    public init(id: String, role: String, kind: String = "text", content: String, at: String? = nil, tools: [String]? = nil, tool: String? = nil,
                source: String? = nil) {
        self.id = id; self.role = role; self.kind = kind; self.content = content; self.at = at; self.tools = tools; self.tool = tool
        self.source = source
    }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        role = try c.decode(String.self, forKey: .role)
        kind = try c.decodeIfPresent(String.self, forKey: .kind) ?? "text"
        content = try c.decodeIfPresent(String.self, forKey: .content) ?? ""
        at = try c.decodeIfPresent(String.self, forKey: .at)
        tools = try c.decodeIfPresent([String].self, forKey: .tools)
        tool = try c.decodeIfPresent(String.self, forKey: .tool)
        source = try c.decodeIfPresent(String.self, forKey: .source)
        // Empty until its transcript names it (Transcript.init(from:)).
        id = try c.decodeIfPresent(String.self, forKey: .id) ?? ""
    }

    public var isTool: Bool { kind == "tool" }
    public var isUser: Bool { role == "user" }
    /// The input of a turn the agent's own follow-up started: written by its runtime, not the owner.
    public var isFollowUp: Bool { isUser && source == "follow_up" }
    public var date: Date? { at.flatMap(Date.init(chatTime:)) }
}

/// `conversations <agent> <session>` and `conversations new`.
public struct Transcript: Codable, Sendable, Equatable {
    public var agent: String
    public var id: String
    /// The session holding the conversation now: an automatic compaction moves it.
    public var tip: String
    /// Older turns were folded into a summary by the engine's automatic compaction.
    public var compacted: Bool
    public var messages: [ChatMessage]

    public init(agent: String, id: String, tip: String, compacted: Bool, messages: [ChatMessage]) {
        self.agent = agent; self.id = id; self.tip = tip; self.compacted = compacted; self.messages = messages
    }

    enum CodingKeys: String, CodingKey { case agent, id, tip, compacted, messages }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        agent = try c.decode(String.self, forKey: .agent)
        id = try c.decode(String.self, forKey: .id)
        tip = try c.decode(String.self, forKey: .tip)
        compacted = try c.decodeIfPresent(Bool.self, forKey: .compacted) ?? false
        messages = Self.namingRows(try c.decodeIfPresent([ChatMessage].self, forKey: .messages) ?? [])
    }

    /// Gives a row the engine sent without an id one that stays the same on every read: the id of
    /// the row before it with an offset ("82+1"), so the window of the latest rows can slide and
    /// the next read of an unchanged transcript is equal to this one.
    static func namingRows(_ rows: [ChatMessage]) -> [ChatMessage] {
        var rows = rows
        var anchor = "start"
        var offset = 0
        var seen = Set<String>()
        for i in rows.indices {
            if rows[i].id.isEmpty || seen.contains(rows[i].id) {
                offset += 1
                rows[i].id = "\(anchor)+\(offset)"
            } else {
                anchor = rows[i].id
                offset = 0
            }
            seen.insert(rows[i].id)
        }
        return rows
    }
}

/// `chat` (and `voice pick`).
public struct ChatReply: Codable, Sendable, Equatable {
    public var agent: String
    public var session: String
    /// The answer; with a voice note sent without text, the note's transcript.
    public var reply: String
    /// The agent answered with a voice note (absent otherwise, and from an older stormo).
    public var audio: ChatAudio?
}

/// A voice note an agent answered with: an MP3 under the instance's .swarm/voice/.
public struct ChatAudio: Codable, Sendable, Equatable {
    public var path: String
    public var mime: String?
    /// The reply was sent with its text too; false: the note alone (the reply is its transcript).
    public var withText: Bool

    public init(path: String, mime: String? = "audio/mpeg", withText: Bool = true) {
        self.path = path
        self.mime = mime
        self.withText = withText
    }

    enum CodingKeys: String, CodingKey { case path, mime, withText }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        path = try c.decode(String.self, forKey: .path)
        mime = try c.decodeIfPresent(String.self, forKey: .mime)
        withText = try c.decodeIfPresent(Bool.self, forKey: .withText) ?? true
    }

    public var url: URL { URL(filePath: path) }
}

/// `conversations clear`.
public struct ClearResult: Codable, Sendable, Equatable {
    public var agent: String
    public var cleared: [String]
    public var removed: Int
}

/// `conversations trust`.
public struct TrustResult: Codable, Sendable, Equatable {
    public var agent: String
    public var conversation: String
    /// It was flagged before the trust.
    public var flagged: Bool

    public init(agent: String, conversation: String, flagged: Bool) {
        self.agent = agent; self.conversation = conversation; self.flagged = flagged
    }
}

extension StormoCLI {
    public func conversations(_ agent: String) async throws -> [Conversation] {
        try await run(["conversations", agent], as: ConversationsResult.self).conversations
    }

    public func transcript(_ agent: String, _ id: String) async throws -> Transcript {
        try await run(["conversations", agent, id], as: Transcript.self)
    }

    public func newConversation(_ agent: String, title: String? = nil) async throws -> Transcript {
        var command = ["conversations", "new", agent]
        if let title, !title.isEmpty { command += ["--name", title] }
        return try await run(command, as: Transcript.self)
    }

    /// One turn: the message goes on stdin (it could read as a flag). Cancelling ends the turn.
    public func send(_ agent: String, session: String, message: String) async throws -> ChatReply {
        try await run(["chat", agent, "-", "--session", session], as: ChatReply.self, stdin: Data(message.utf8))
    }

    public func clearConversation(_ agent: String, _ id: String) async throws -> ClearResult {
        try await run(["conversations", "clear", agent, id], as: ClearResult.self)
    }

    /// Clears the agent's direct conversations (a Slack thread's or a schedule's stay).
    public func clearConversations(_ agent: String) async throws -> ClearResult {
        try await run(["conversations", "clear", agent, "--all"], as: ClearResult.self)
    }

    /// The owner's trust: the conversation's flag is cleared, a person-only one included; anything
    /// new from outside flags it again. `busy` while a turn runs in it.
    public func trust(agent: String, id: String) async throws -> TrustResult {
        try await run(["conversations", "trust", agent, id], as: TrustResult.self)
    }
}

extension Date {
    /// RFC 3339 with or without fractional seconds.
    public init?(chatTime s: String) {
        if let d = try? Date(s, strategy: .iso8601) {
            self = d
        } else if let d = try? Date(s, strategy: .iso8601.year().month().day().time(includingFractionalSeconds: true)) {
            self = d
        } else {
            return nil
        }
    }
}
