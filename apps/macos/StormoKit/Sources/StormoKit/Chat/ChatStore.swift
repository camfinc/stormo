import Foundation
import Observation

/// What the chat needs from `stormo` (StormoCLI; a fake in tests).
public protocol ChatBackend: Sendable {
    func conversations(_ agent: String) async throws -> [Conversation]
    func transcript(_ agent: String, _ id: String) async throws -> Transcript
    func newConversation(_ agent: String, title: String?) async throws -> Transcript
    func send(_ agent: String, session: String, message: String) async throws -> ChatReply
    func clearConversation(_ agent: String, _ id: String) async throws -> ClearResult
    func clearConversations(_ agent: String) async throws -> ClearResult
    func trust(agent: String, id: String) async throws -> TrustResult
}

extension StormoCLI: ChatBackend {}

/// Why the chat could not do something, by the CLI's error code (docs/api.md).
public struct ChatProblem: Equatable, Sendable {
    /// The agent's API on this Mac did not answer: its container is up but the server inside is not
    /// listening yet (or is restarting), so the request was refused or cut off.
    static func unreachable(_ message: String) -> Bool {
        let m = message.lowercased()
        guard m.contains("127.0.0.1") || m.contains("localhost") else { return false }
        return m.hasSuffix(": eof") || m.contains("connection refused") || m.contains("connection reset")
            || m.contains("server closed") || m.contains("empty reply")
    }

    public enum Kind: Sendable { case notRunning, starting, busy, notFound, other }
    public var kind: Kind
    public var message: String

    public init(kind: Kind, message: String) {
        self.kind = kind
        self.message = message
    }

    public init(_ error: any Error) {
        let code = (error as? CLIError)?.code
        kind = switch code {
        case "not_running": .notRunning
        case "busy": .busy
        case "not_found": .notFound
        default: Self.unreachable(error.localizedDescription) ? .starting : .other
        }
        message = switch kind {
        case .notRunning: "The agent is not running here. Start it to chat."
        case .starting: "The agent isn't ready yet. It is still starting up; the chat connects on its own when it is."
        case .busy: "The agent is busy with other turns. Try again in a moment."
        default: error.localizedDescription
        }
    }

    /// Why a trust did not go through: `busy` is a turn running in the conversation itself.
    public init(trusting error: any Error) {
        self.init(error)
        switch (error as? CLIError)?.code {
        case "busy": message = "A turn is running in it; try again in a moment."
        case "unsupported": message = "This agent's engine cannot trust a conversation from here."
        default: break
        }
    }
}

/// When the open conversation is read again with no turn of the app's in flight (a follow-up the
/// agent set itself, a turn from elsewhere): soon after it last changed, less often the longer it
/// stays the same.
public struct RefreshSchedule: Equatable, Sendable {
    public var fastest: Duration
    public var slowest: Duration
    /// The wait before the next read.
    public private(set) var delay: Duration

    public init(fastest: Duration, slowest: Duration) {
        self.fastest = fastest
        self.slowest = max(slowest, fastest)
        delay = fastest
    }

    /// A read found the conversation changed (back to the fastest) or the same (half as long again).
    public mutating func record(changed: Bool) {
        delay = changed ? fastest : min(delay * 1.5, slowest)
    }

    /// Something says the conversation may move (opened, a turn just ended): read it soon.
    public mutating func reset() { delay = fastest }

    /// Whether a read is due `since` the last one; a nudge (the agent did something) waits only the
    /// fastest interval, so a busy agent is read at most that often.
    public func isDue(since: Duration, nudged: Bool) -> Bool {
        since >= (nudged ? fastest : delay)
    }
}

extension Transcript {
    /// The same rows as `other`, as far as a re-read can tell cheaply: the session, the
    /// compaction, the number of rows and the last one. Rows are only appended, so this is what
    /// moves when anything does.
    public func sameRows(as other: Transcript) -> Bool {
        tip == other.tip && compacted == other.compacted && messages.count == other.messages.count
            && messages.last == other.messages.last
    }
}

/// A voice note the agent answered one of the app's turns with, and the reply that came with it.
public struct VoiceNote: Equatable, Sendable {
    public var reply: String
    public var audio: ChatAudio
    /// The transcript row it belongs to, once the conversation was read after the turn.
    public var row: String?
}

/// A turn on its way: the message shows at once, the reply when the agent has finished.
public struct PendingTurn: Equatable, Sendable {
    public var agent: String
    public var conversation: String?
    public var text: String
    public var started: Date
}

/// The Chat section: one agent's conversations, the open one's transcript, a turn in flight. Each
/// agent has one ongoing chat with the owner (`ongoing`), opened when the agent is chosen; other
/// conversations are opened on purpose.
@MainActor @Observable
public final class ChatStore {
    /// The owner's ongoing chat with an agent, the app's own: not `stormo chat`'s default session
    /// (`swarm-local`), which scripts and test runs from the terminal fill. Sending to it creates it.
    public static let ongoing = "stormo-app"

    public var backend: (any ChatBackend)?
    public private(set) var agent: String?
    public private(set) var conversations: [Conversation] = []
    public private(set) var loadingList = false
    /// The open conversation; nil is a new one, created by its first message.
    public private(set) var selection: String?
    public private(set) var transcript: Transcript?
    public private(set) var loadingTranscript = false
    public private(set) var pending: PendingTurn?
    /// The conversation a trust is on its way for.
    public private(set) var trusting: String?
    /// Voice notes of the app's turns, by agent and conversation ("agent/id"), oldest first: only the
    /// chat result carries them, the transcript does not (in memory only).
    public private(set) var voiceNotes: [String: [VoiceNote]] = [:]
    public var problem: ChatProblem? {
        didSet { if problem?.kind == .starting { retryWhileStarting() } }
    }
    @ObservationIgnored private var retryTask: Task<Void, Never>?

    /// How often, and for how long, a starting agent is tried again before the problem stays.
    public var startingRetry: (every: Duration, for: Duration) = (.seconds(2), .seconds(120))

    /// How often a running turn's transcript is re-read, to show its tool calls as they happen.
    public var progressInterval: Duration = .seconds(2.5)

    @ObservationIgnored private var sendTask: Task<Void, Never>?

    /// How often the open conversation is read again while nothing of the app's is in flight
    /// (RefreshSchedule): the fastest right after a change, backing off to the slowest.
    public var refreshInterval: (fastest: Duration, slowest: Duration) = (.seconds(5), .seconds(30))
    /// The chat is on screen in a window someone can see (set by the view).
    @ObservationIgnored public var isVisible = false
    /// The open agent runs (from the fleet, observe(_:)).
    @ObservationIgnored public private(set) var agentRunning = false
    /// The agent did something since the last read (from the fleet, observe(_:)).
    @ObservationIgnored private(set) var nudged = false
    @ObservationIgnored private var activityMark: String?
    @ObservationIgnored private var refreshTask: Task<Void, Never>?

    public init(backend: (any ChatBackend)? = nil) {
        self.backend = backend
    }

    /// The instance the conversations belong to: another one starts the store over.
    public private(set) var scope: String?

    public func use(_ backend: (any ChatBackend)?, scope: String?) {
        self.backend = backend
        guard scope != self.scope else { return }
        self.scope = scope
        cancelSend()
        agent = nil
        voiceNotes = [:]
        conversations = []
        selection = nil
        transcript = nil
        problem = nil
    }

    public var isSending: Bool { pending != nil }

    /// The open conversation's row; the ongoing chat has one before its first message too.
    public var selected: Conversation? {
        if let c = conversations.first(where: { $0.id == selection }) { return c }
        return selection == Self.ongoing ? Conversation(id: Self.ongoing, channel: "direct") : nil
    }

    /// The agent's ongoing chat is open.
    public var isOngoing: Bool { selection == Self.ongoing }

    /// The open conversation takes messages: a new one, the ongoing chat, or one started through
    /// the API. One not known yet (its agent's list still loading, or not read) takes none: it may
    /// be a WhatsApp chat or a swarm thread.
    public var canSend: Bool { selection == nil || (selected?.isDirect ?? false) }

    /// The pending turn, when it belongs to what is on screen.
    public var visiblePending: PendingTurn? {
        guard let p = pending, p.agent == agent, p.conversation == selection else { return nil }
        return p
    }

    /// Chooses an agent and opens its ongoing chat (the same agent again: back to that chat).
    public func selectAgent(_ id: String?) async {
        guard id != agent else {
            if id != nil, !isOngoing { await open(Self.ongoing) }
            return
        }
        switchAgent(id)
        guard id != nil else { return }
        // The chat first; a pick made while the list loads is not overridden.
        await open(Self.ongoing)
        await refreshList()
    }

    /// Opens a conversation of agent id (from the overview of all chats, which knows its row): the
    /// agent's ongoing chat only when that is the one asked for. The row stands in for the agent's
    /// list until that loads, so where the conversation happens (and whether it takes messages) is
    /// known from the start.
    public func show(agent id: String, conversation: Conversation) async {
        if id != agent {
            switchAgent(id)
            conversations = [conversation]
            selection = conversation.id
        }
        await open(conversation.id)
        await refreshList()
    }

    private func switchAgent(_ id: String?) {
        agent = id
        conversations = []
        selection = nil
        transcript = nil
        problem = nil
    }

    /// Reads the agent's conversations; a quiet read (the background refresh) shows no progress
    /// and keeps a failure to itself.
    public func refreshList(quiet: Bool = false) async {
        guard let backend, let agent else { return }
        if !quiet { loadingList = true }
        defer { if !quiet { loadingList = false } }
        do {
            let list = try await backend.conversations(agent)
            guard agent == self.agent else { return }
            if list != conversations { conversations = list }
            if !quiet { problem = nil }
        } catch {
            guard agent == self.agent, !quiet else { return }
            problem = ChatProblem(error)
        }
    }

    /// Opens a conversation (nil: a new one).
    public func open(_ id: String?) async {
        selection = id
        transcript = nil
        guard let id else { return }
        loadingTranscript = true
        defer { if selection == id { loadingTranscript = false } }
        await reloadTranscript(id)
    }

    /// Reads the open conversation again; true when what is shown changed. Unchanged rows are
    /// left as they are, so nothing on screen is drawn again. A quiet read (the background
    /// refresh) keeps a failure to itself, but for a conversation cleared elsewhere.
    @discardableResult
    private func reloadTranscript(_ id: String, quiet: Bool = false) async -> Bool {
        guard let backend, let agent else { return false }
        do {
            let t = try await backend.transcript(agent, id)
            guard agent == self.agent, selection == id else { return false }
            if problem?.kind == .starting { problem = nil }
            return apply(t)
        } catch {
            guard agent == self.agent, selection == id else { return false }
            let p = ChatProblem(error)
            if p.kind == .notFound && id == Self.ongoing {
                // Not started yet, or cleared: the first message creates it.
                conversations.removeAll { $0.id == id }
                return apply(Transcript(agent: agent, id: id, tip: id, compacted: false, messages: []))
            } else if p.kind == .notFound {
                // Cleared elsewhere.
                conversations.removeAll { $0.id == id }
                selection = nil
                transcript = nil
                return true
            } else if !quiet {
                problem = p
            }
            return false
        }
    }

    /// Shows a transcript read again, unless it has the rows already shown.
    func apply(_ t: Transcript) -> Bool {
        if let shown = transcript, shown.id == t.id, shown.sameRows(as: t) { return false }
        transcript = t
        return true
    }

    // MARK: Refresh

    /// Keeps the open conversation current while the chat is on screen: a follow-up the agent set
    /// itself, or a turn from elsewhere, is appended later. Reads only while the window is visible,
    /// the agent runs and no turn of the app's is in flight (that one reads its own progress), less
    /// often while nothing changes; a change also refreshes the list. Runs until stopRefreshing().
    public func startRefreshing() {
        guard refreshTask == nil else { return }
        let (fastest, slowest) = refreshInterval
        let slice = min(fastest, .seconds(1))
        refreshTask = Task { [weak self] in
            var schedule = RefreshSchedule(fastest: fastest, slowest: slowest)
            var last = ContinuousClock.now
            var watched: String?
            var wasSending = false
            while !Task.isCancelled {
                try? await Task.sleep(for: slice)
                guard !Task.isCancelled, let self else { return }
                let key = self.agent.map { "\($0)/\(self.selection ?? "")" }
                if key != watched {
                    // Another conversation: it was just read when opened.
                    watched = key
                    schedule.reset()
                    last = .now
                    continue
                }
                if self.isSending {
                    wasSending = true
                    continue
                }
                if wasSending {
                    // The turn just ended and read the conversation; it may have set a follow-up.
                    wasSending = false
                    schedule.reset()
                    last = .now
                    continue
                }
                guard schedule.isDue(since: .now - last, nudged: self.nudged), let id = self.selection else { continue }
                self.nudged = false
                guard self.canRefresh else { continue }
                last = .now
                let changed = await self.reloadTranscript(id, quiet: true)
                last = .now
                schedule.record(changed: changed)
                if changed { await self.refreshList(quiet: true) }
            }
        }
    }

    public func stopRefreshing() {
        refreshTask?.cancel()
        refreshTask = nil
    }

    /// Whether a background read may run now.
    var canRefresh: Bool {
        guard isVisible, agentRunning, backend != nil, agent != nil, selection != nil, !loadingTranscript, !isSending else { return false }
        return problem?.kind != .notRunning && problem?.kind != .starting
    }

    /// What the fleet (polled anyway) says about the open agent: whether it runs, and whether it did
    /// something since it was last seen (its office timeline moved, or its last activity), which
    /// makes a read due sooner. A hint only: the schedule reads the conversation without it.
    public func observe(_ fleetAgent: FleetAgent?) {
        guard let a = fleetAgent, a.id == agent else {
            agentRunning = false
            activityMark = nil
            return
        }
        agentRunning = a.state == "running"
        let mark = "\(a.id)|\(a.office?.seq ?? -1)|\(a.office?.working ?? false)|\(a.activity?.lastActive ?? "")"
        if let old = activityMark, old != mark { nudged = true }
        activityMark = mark
    }

    /// Sends a message in the open conversation, starting one when none is open.
    public func send(_ text: String) {
        let text = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty, !isSending, canSend, let backend, let agent else { return }
        problem = nil
        pending = PendingTurn(agent: agent, conversation: selection, text: text, started: .now)
        let interval = progressInterval
        sendTask = Task { [weak self] in
            var conversation = self?.selection
            var progress: Task<Void, Never>?
            defer { progress?.cancel() }
            do {
                if conversation == nil {
                    let made = try await backend.newConversation(agent, title: Self.title(for: text))
                    conversation = made.id
                    guard let self else { return }
                    let row = Conversation(id: made.id, title: Self.title(for: text), startedAt: Date.now.ISO8601Format())
                    if self.agent == agent {
                        self.conversations.insert(row, at: 0)
                        if self.selection == nil {
                            self.selection = made.id
                            self.transcript = made
                        }
                    }
                    self.pending?.conversation = made.id
                }
                guard let id = conversation else { return }
                progress = Task { [weak self] in
                    while !Task.isCancelled {
                        try? await Task.sleep(for: interval)
                        guard !Task.isCancelled, let self, self.agent == agent, self.selection == id else { continue }
                        await self.reloadTranscript(id)
                    }
                }
                let reply = try await backend.send(agent, session: id, message: text)
                progress?.cancel()
                guard let self else { return }
                self.pending = nil
                if let audio = reply.audio {
                    self.voiceNotes["\(agent)/\(id)", default: []].append(VoiceNote(reply: reply.reply, audio: audio))
                }
                if self.agent == agent {
                    if self.selection == id {
                        await self.reloadTranscript(id)
                        self.placeVoiceNote(agent: agent, conversation: id)
                    }
                    await self.refreshList()
                }
            } catch {
                guard let self else { return }
                self.pending = nil
                if !(error is CancellationError) { self.problem = ChatProblem(error) }
                if self.agent == agent, let id = conversation, self.selection == id { await self.reloadTranscript(id) }
            }
        }
    }

    /// The voice note an assistant row of the open conversation carries, if any.
    public func voiceNote(for message: ChatMessage) -> ChatAudio? {
        guard !message.isUser, !message.isTool, let agent, let id = selection, let notes = voiceNotes["\(agent)/\(id)"] else { return nil }
        if let n = notes.last(where: { $0.row == message.id }) { return n.audio }
        let text = message.content.trimmingCharacters(in: .whitespacesAndNewlines)
        return notes.last(where: { $0.row == nil && $0.reply.trimmingCharacters(in: .whitespacesAndNewlines) == text })?.audio
    }

    /// Ties the conversation's newest voice note to its row: the assistant row with its reply's text,
    /// else (the transcript may word it apart) the last assistant row.
    private func placeVoiceNote(agent: String, conversation id: String) {
        let key = "\(agent)/\(id)"
        guard let i = voiceNotes[key]?.indices.last, voiceNotes[key]?[i].row == nil, let rows = transcript?.messages else { return }
        let answers = rows.filter { !$0.isUser && !$0.isTool }
        let reply = voiceNotes[key]?[i].reply.trimmingCharacters(in: .whitespacesAndNewlines)
        voiceNotes[key]?[i].row = (answers.last { $0.content.trimmingCharacters(in: .whitespacesAndNewlines) == reply } ?? answers.last)?.id
    }

    /// Tries the agent again until it answers (which clears the problem) or the time runs out.
    private func retryWhileStarting() {
        guard retryTask == nil else { return }
        let (every, limit) = startingRetry
        retryTask = Task { [weak self] in
            let end = ContinuousClock.now + limit
            while ContinuousClock.now < end {
                try? await Task.sleep(for: every)
                guard !Task.isCancelled, let self, self.problem?.kind == .starting else { break }
                await self.refreshList()
                if let id = self.selection, self.problem == nil { await self.reloadTranscript(id) }
            }
            guard let self else { return }
            self.retryTask = nil
            if !Task.isCancelled, self.problem?.kind == .starting {
                self.problem = ChatProblem(kind: .other, message: "The agent did not come up. Its logs say why (stormo logs).")
            }
        }
    }

    /// Stops waiting for the turn in flight (ends the `stormo chat` process).
    public func cancelSend() {
        sendTask?.cancel()
        sendTask = nil
        pending = nil
    }

    public func clear(_ id: String) async {
        guard let backend, let agent else { return }
        do {
            _ = try await backend.clearConversation(agent, id)
        } catch {
            let p = ChatProblem(error)
            if p.kind != .notFound {
                problem = p
                return
            }
        }
        guard agent == self.agent else { return }
        voiceNotes["\(agent)/\(id)"] = nil
        conversations.removeAll { $0.id == id }
        if selection == id {
            // Back to the ongoing chat (empty, when that was the one cleared).
            await open(Self.ongoing)
        }
    }

    /// The owner trusts conversation id: its flag is cleared, a person-only one included (anything
    /// new from outside flags it again), then the list is read again. False when it did not go
    /// through (problem says why: busy while a turn runs in it).
    @discardableResult
    public func trust(_ id: String) async -> Bool {
        guard let backend, let agent, trusting == nil else { return false }
        trusting = id
        defer { trusting = nil }
        do {
            _ = try await backend.trust(agent: agent, id: id)
        } catch {
            guard agent == self.agent else { return false }
            problem = ChatProblem(trusting: error)
            // Cleared or moved elsewhere: show what there is now, keeping the problem.
            await refreshList(quiet: true)
            return false
        }
        guard agent == self.agent else { return true }
        if let i = conversations.firstIndex(where: { $0.id == id }) {
            conversations[i].marked = false
            conversations[i].markedOutside = false
            conversations[i].why = nil
        }
        await refreshList()
        return true
    }

    /// Clears every direct conversation of the agent.
    public func clearAll() async {
        guard let backend, let agent else { return }
        do {
            _ = try await backend.clearConversations(agent)
        } catch {
            problem = ChatProblem(error)
        }
        guard agent == self.agent else { return }
        if let s = selected, s.isDirect {
            await open(Self.ongoing)
        }
        await refreshList()
    }

    /// A new conversation's title: its first line, shortened.
    nonisolated static func title(for text: String) -> String {
        let line = text.split(whereSeparator: \.isNewline).first.map(String.init) ?? text
        return line.count > 60 ? String(line.prefix(57)) + "…" : line
    }
}
