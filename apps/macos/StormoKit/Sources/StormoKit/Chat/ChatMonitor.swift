import Foundation
import Observation

/// One conversation in the overview of all chats: whose it is, and its row.
public struct MonitoredConversation: Identifiable, Equatable, Sendable {
    public var agent: String
    public var conversation: Conversation

    public init(agent: String, conversation: Conversation) {
        self.agent = agent
        self.conversation = conversation
    }

    public var id: String { "\(agent)/\(conversation.id)" }
}

/// What the overview shows: one agent or all, one place or all, flagged ones only, words in the
/// title, the preview or the agent's name.
public struct ChatFilter: Equatable, Sendable {
    public var agent: String?
    public var place: ChatPlace?
    public var flaggedOnly = false
    public var text = ""

    public init(agent: String? = nil, place: ChatPlace? = nil, flaggedOnly: Bool = false, text: String = "") {
        self.agent = agent
        self.place = place
        self.flaggedOnly = flaggedOnly
        self.text = text
    }

    public var isEmpty: Bool { agent == nil && place == nil && !flaggedOnly && words.isEmpty }

    private var words: [String] {
        text.lowercased().split(whereSeparator: \.isWhitespace).map(String.init)
    }

    public func matches(_ row: MonitoredConversation, agentName: String) -> Bool {
        if let agent, row.agent != agent { return false }
        let c = row.conversation
        if let place, c.place != place { return false }
        if flaggedOnly && !c.isFlagged { return false }
        let words = words
        guard !words.isEmpty else { return true }
        let hay = [c.title, c.preview, agentName, row.agent, c.place.label].compactMap { $0?.lowercased() }.joined(separator: "\n")
        return words.allSatisfy { hay.contains($0) }
    }
}

/// The overview of all chats: every agent's conversations (the latest 200 of each, docs/api.md),
/// newest first, narrowed by a filter. In memory only: titles and previews are client data.
@MainActor @Observable
public final class ChatMonitor {
    public var backend: (any ChatBackend)?
    public private(set) var rows: [MonitoredConversation] = []
    public private(set) var loading = false
    /// Agents whose conversations could not be read on the last refresh (not running, among others).
    public private(set) var unread: [String] = []
    public var filter = ChatFilter()
    /// How often the overview is read again while it is on screen.
    public var refreshInterval: Duration = .seconds(20)
    /// The overview is in a window someone can see (set by the view): no reads otherwise.
    @ObservationIgnored public var isVisible = true
    @ObservationIgnored private var refreshTask: Task<Void, Never>?
    @ObservationIgnored private var scope: String?
    /// Counts reads: one answered after a newer read started, or after the instance changed, is
    /// dropped (it would bring back older rows, or another instance's).
    @ObservationIgnored private var reads = 0

    public init(backend: (any ChatBackend)? = nil) {
        self.backend = backend
    }

    /// The instance the conversations belong to: another one starts the overview over.
    public func use(_ backend: (any ChatBackend)?, scope: String?) {
        self.backend = backend
        guard scope != self.scope else { return }
        self.scope = scope
        reads += 1
        rows = []
        unread = []
        filter = ChatFilter()
    }

    /// The rows the filter keeps; names maps an agent's id to its name.
    public func filtered(names: [String: String] = [:]) -> [MonitoredConversation] {
        guard !filter.isEmpty else { return rows }
        return rows.filter { filter.matches($0, agentName: names[$0.agent] ?? $0.agent) }
    }

    /// Flagged conversations across the agents.
    public var flagged: Int { rows.count { $0.conversation.isFlagged } }

    /// Reads every agent's conversations at once; an agent that does not answer keeps the rows it
    /// had (listed in unread).
    public func refresh(agents: [String], quiet: Bool = false) async {
        guard let backend else { return }
        reads += 1
        let read = reads
        if !quiet { loading = true }
        defer { if !quiet { loading = false } }
        let lists = await withTaskGroup(of: (String, [Conversation]?).self) { group in
            for a in agents {
                group.addTask { (a, try? await backend.conversations(a)) }
            }
            var out: [String: [Conversation]?] = [:]
            for await (a, list) in group { out[a] = list }
            return out
        }
        guard read == reads else { return }
        let known = Set(agents)
        var next = rows.filter { known.contains($0.agent) && lists[$0.agent] == .some(nil) }
        for (a, list) in lists {
            guard let list else { continue }
            next += list.map { MonitoredConversation(agent: a, conversation: $0) }
        }
        let sorted = Self.newestFirst(next)
        if sorted != rows { rows = sorted }
        let failed = lists.filter { $0.value == nil }.map(\.key).sorted()
        if failed != unread { unread = failed }
    }

    /// Takes in what the open agent's chat read of its conversations (ChatStore.conversations), so
    /// a clear or a trust there shows here without a refresh.
    public func merge(agent: String, conversations: [Conversation]) {
        guard rows.contains(where: { $0.agent == agent }) || !conversations.isEmpty else { return }
        let next = Self.newestFirst(rows.filter { $0.agent != agent } + conversations.map { MonitoredConversation(agent: agent, conversation: $0) })
        if next != rows { rows = next }
    }

    /// Keeps the overview current while it is on screen (agents() gives the fleet's ids each time).
    public func startRefreshing(agents: @escaping @MainActor () -> [String]) {
        guard refreshTask == nil else { return }
        let every = refreshInterval
        refreshTask = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(for: every)
                guard !Task.isCancelled, let self else { return }
                guard self.isVisible else { continue }
                await self.refresh(agents: agents(), quiet: true)
            }
        }
    }

    public func stopRefreshing() {
        refreshTask?.cancel()
        refreshTask = nil
    }

    static func newestFirst(_ rows: [MonitoredConversation]) -> [MonitoredConversation] {
        // Each row's date once: parsing it is the cost, not the comparing.
        let keyed: [(row: MonitoredConversation, at: Date)] = rows.map { r in (r, r.conversation.activeDate ?? .distantPast) }
        let sorted = keyed.sorted { a, b in a.at != b.at ? a.at > b.at : a.row.id < b.row.id }
        return sorted.map(\.row)
    }
}
