import Foundation
import Testing

@testable import StormoKit

@Suite struct ChatDecodingTests {
    @Test func transcriptFromCLI() throws {
        let line = #"{"event":"result","data":{"agent":"atlas","id":"api_1","tip":"api_1b","compacted":true,"messages":[{"id":"82","role":"user","kind":"text","content":"Hi","at":"2026-10-09T19:12:52Z"},{"role":"assistant","kind":"tool","content":"","tools":["web_search"]},{"id":"83","role":"assistant","kind":"text","content":"OK","at":"2026-10-09T19:12:55Z"}]}}"#
        let t = try #require(try CLIEvent(line: line)?.decode(Transcript.self))
        #expect(t.compacted && t.tip == "api_1b" && t.messages.count == 3)
        #expect(t.messages[1].isTool && t.messages[1].tools == ["web_search"])
        #expect(t.messages[0].date != nil && t.messages[0].isUser)
    }

    @Test func followUpRows() throws {
        let line = #"{"event":"result","data":{"agent":"atlas","id":"api_1","tip":"api_1","compacted":false,"messages":[{"id":"1","role":"user","kind":"text","content":"Say hola in 10 s"},{"id":"2","role":"assistant","kind":"text","content":"Will do"},{"id":"3","role":"user","kind":"text","content":"Say hola","source":"follow_up"},{"id":"4","role":"user","kind":"text","content":"x","source":"something_new"},{"id":"5","role":"assistant","kind":"text","content":"hola","source":"follow_up"}]}}"#
        let rows = try #require(try CLIEvent(line: line)?.decode(Transcript.self)).messages
        #expect(!rows[0].isFollowUp && rows[0].isUser && rows[0].source == nil)
        #expect(rows[2].isFollowUp && rows[2].isUser && rows[2].source == "follow_up")
        // An unknown source is the owner's row, as before; only a user row can be a follow-up.
        #expect(rows[3].isUser && !rows[3].isFollowUp)
        #expect(!rows[4].isFollowUp)
    }

    @Test func rowsWithoutIDsStayTheSameAcrossReads() throws {
        let line = #"{"event":"result","data":{"agent":"atlas","id":"api_1","tip":"api_1","compacted":false,"messages":[{"role":"user","kind":"text","content":"a"},{"id":"82","role":"user","kind":"text","content":"Hi"},{"role":"assistant","kind":"tool","content":"","tools":["web_search"]},{"role":"tool","kind":"tool","content":"r","tool":"web_search"},{"id":"83","role":"assistant","kind":"text","content":"OK"},{"id":"83","role":"assistant","kind":"text","content":"again"}]}}"#
        let a = try #require(try CLIEvent(line: line)?.decode(Transcript.self))
        let b = try #require(try CLIEvent(line: line)?.decode(Transcript.self))
        #expect(a == b)
        #expect(a.messages.map(\.id) == ["start+1", "82", "82+1", "82+2", "83", "83+1"])
        #expect(Set(a.messages.map(\.id)).count == a.messages.count)
    }

    @Test func conversationsFromCLI() throws {
        let line = #"{"event":"result","data":{"agent":"atlas","conversations":[{"id":"a","title":"Plan","source":"api_server","lastActive":"2026-10-09T19:12:55Z","messages":4,"ended":false,"compacted":true},{"id":"b","source":"cron","preview":"Daily report","messages":6,"ended":true}]}}"#
        let list = try #require(try CLIEvent(line: line)?.decode(ConversationsResult.self)).conversations
        #expect(list[0].isDirect && list[0].displayTitle == "Plan" && list[0].activeDate != nil && list[0].compacted == true)
        #expect(!list[1].isDirect && list[1].displayTitle == "Daily report" && list[1].sourceLabel == "Scheduled")
    }

    @Test func flagsFromCLI() throws {
        let line = #"{"event":"result","data":{"agent":"atlas","conversations":[{"id":"a","source":"api_server","messages":1,"ended":false,"compacted":false,"marked":false,"markedOutside":false},{"id":"b","source":"slack","messages":2,"ended":false,"compacted":false,"marked":true,"markedOutside":false,"why":"read the thread's [unverified] messages (thread_context)"},{"id":"c","source":"slack","messages":3,"ended":false,"compacted":true,"marked":true,"markedOutside":true}]}}"#
        let list = try #require(try CLIEvent(line: line)?.decode(ConversationsResult.self)).conversations
        #expect(!list[0].isFlagged && list[0].flagLabel == nil)
        #expect(list[1].isFlagged && !list[1].waitsForPerson && list[1].flagLabel == "Flagged")
        #expect(list[1].flagHelp == "Flagged for: read the thread's [unverified] messages (thread_context).")
        #expect(list[1].trustExplanation(agent: "Atlas").hasSuffix("Anything new from outside flags it again."))
        #expect(list[2].isFlagged && list[2].waitsForPerson && list[2].flagLabel == "Waiting for you" && list[2].flagReason == nil)
        #expect(list[2].flagHelp.hasSuffix("Only you can clear it."))
        #expect(list[2].trustExplanation(agent: "Atlas").contains("it waits for you"))
    }

    @Test func channelsFromCLI() throws {
        let line = #"{"event":"result","data":{"agent":"atlas","conversations":[{"id":"swarm-local","source":"api_server","messages":2,"ended":false,"channel":"direct"},{"id":"whatsapp-9","source":"api_server","messages":2,"ended":false,"channel":"whatsapp"},{"id":"swarm-bus-3","source":"api_server","messages":2,"ended":false,"channel":"swarm"},{"id":"c","source":"cron","messages":1,"ended":true,"channel":"schedule"},{"id":"o","source":"cli","messages":1,"ended":true,"channel":"cli"}]}}"#
        let list = try #require(try CLIEvent(line: line)?.decode(ConversationsResult.self)).conversations
        #expect(list.map(\.place) == [.direct, .whatsapp, .swarm, .schedule, .other])
        #expect(list.map(\.isDirect) == [true, false, false, false, false])
        #expect(list[1].sourceLabel == "WhatsApp" && list[2].sourceLabel == "Between agents")
    }

    @Test func olderCLIWithoutFlags() throws {
        // A stormo from before the flags: nothing is flagged.
        let line = #"{"event":"result","data":{"agent":"atlas","conversations":[{"id":"a","source":"slack","messages":4,"ended":false}]}}"#
        let c = try #require(try CLIEvent(line: line)?.decode(ConversationsResult.self)?.conversations.first)
        #expect(c.marked == nil && c.markedOutside == nil && c.why == nil)
        #expect(!c.isFlagged && c.flagLabel == nil)
    }

    @Test func trustResultFromCLI() throws {
        let line = #"{"event":"result","data":{"agent":"atlas","conversation":"slack-C1-1","flagged":true}}"#
        let r = try #require(try CLIEvent(line: line)?.decode(TrustResult.self))
        #expect(r == TrustResult(agent: "atlas", conversation: "slack-C1-1", flagged: true))
    }

    @Test func errorCodes() {
        #expect(ChatProblem(CLIError(code: "not_running", message: "x", status: 1, stderr: "")).kind == .notRunning)
        #expect(ChatProblem(CLIError(code: "busy", message: "x", status: 1, stderr: "")).kind == .busy)
        #expect(ChatProblem(CLIError(code: "failed", message: "boom", status: 1, stderr: "")).message == "boom")
        let eof = #"nova: Get "http://127.0.0.1:18649/api/sessions/api_1/messages?limit=500&order=latest": EOF"#
        #expect(ChatProblem(CLIError(code: "failed", message: eof, status: 1, stderr: "")).kind == .starting)
        let refused = #"nova: Post "http://127.0.0.1:18649/api/sessions": dial tcp 127.0.0.1:18649: connect: connection refused"#
        #expect(ChatProblem(CLIError(code: "failed", message: refused, status: 1, stderr: "")).kind == .starting)
        #expect(ChatProblem(CLIError(code: "failed", message: "openrouter: EOF", status: 1, stderr: "")).kind == .other)
        let busy = ChatProblem(trusting: CLIError(code: "busy", message: "x", status: 1, stderr: ""))
        #expect(busy.kind == .busy && busy.message == "A turn is running in it; try again in a moment.")
        #expect(ChatProblem(trusting: CLIError(code: "failed", message: "boom", status: 1, stderr: "")).message == "boom")
    }

    @Test func titles() {
        #expect(ChatStore.title(for: "First line\nsecond") == "First line")
        #expect(ChatStore.title(for: String(repeating: "a", count: 80)).count == 58)
    }
}

/// An agent's sessions in memory.
actor FakeChat: ChatBackend {
    var sessions: [String: Transcript] = [:]
    var list: [Conversation] = []
    var running = true
    var next = 0
    /// A turn runs in this conversation: a trust there is busy.
    var turnIn: String?
    var trusted: [String] = []

    init(_ list: [Conversation] = []) {
        self.list = list
        for c in list { sessions[c.id] = Transcript(agent: "ada", id: c.id, tip: c.id, compacted: false, messages: []) }
    }

    /// Transcript reads so far.
    var reads = 0

    func stop() { running = false }

    /// A row the agent's runtime adds on its own (a follow-up coming due).
    func append(_ id: String, _ m: ChatMessage) { sessions[id]?.messages.append(m) }

    private func check() throws {
        if !running { throw CLIError(code: "not_running", message: "ada: not running locally", status: 1, stderr: "") }
    }

    func conversations(_ agent: String) async throws -> [Conversation] { try check(); return list }

    func transcript(_ agent: String, _ id: String) async throws -> Transcript {
        try check()
        reads += 1
        guard let t = sessions[id] else { throw CLIError(code: "not_found", message: "", status: 1, stderr: "") }
        return t
    }

    func newConversation(_ agent: String, title: String?) async throws -> Transcript {
        try check()
        next += 1
        let id = "api_\(next)"
        let t = Transcript(agent: agent, id: id, tip: id, compacted: false, messages: [])
        sessions[id] = t
        list.insert(Conversation(id: id, title: title), at: 0)
        return t
    }

    func send(_ agent: String, session: String, message: String) async throws -> ChatReply {
        try check()
        if sessions[session] == nil {
            // The engines create a conversation sent to before it exists (the ongoing chat).
            sessions[session] = Transcript(agent: agent, id: session, tip: session, compacted: false, messages: [])
            list.insert(Conversation(id: session, channel: "direct"), at: 0)
        }
        sessions[session]?.messages += [ChatMessage(id: "u\(message)", role: "user", content: message),
                                        ChatMessage(id: "a\(message)", role: "assistant", content: "echo \(message)")]
        // "say …" answers with a voice note alone, "tell …" with a note whose transcript reads apart.
        let audio = message.hasPrefix("say ") ? ChatAudio(path: "/tmp/acme/.swarm/voice/\(message.count).mp3", withText: false)
            : message.hasPrefix("tell ") ? ChatAudio(path: "/tmp/acme/.swarm/voice/t.mp3") : nil
        return ChatReply(agent: agent, session: session, reply: message.hasPrefix("tell ") ? "Told." : "echo \(message)", audio: audio)
    }

    func clearConversation(_ agent: String, _ id: String) async throws -> ClearResult {
        try check()
        sessions[id] = nil
        list.removeAll { $0.id == id }
        return ClearResult(agent: agent, cleared: [id], removed: 1)
    }

    func clearConversations(_ agent: String) async throws -> ClearResult {
        try check()
        let ids = list.filter(\.isDirect).map(\.id)
        for id in ids { sessions[id] = nil }
        list.removeAll(where: \.isDirect)
        return ClearResult(agent: agent, cleared: ids, removed: ids.count)
    }

    func runTurn(in id: String?) { turnIn = id }

    func trust(agent: String, id: String) async throws -> TrustResult {
        try check()
        if turnIn == id { throw CLIError(code: "busy", message: "ada: busy", status: 1, stderr: "") }
        guard let i = list.firstIndex(where: { $0.id == id }) else { throw CLIError(code: "not_found", message: "", status: 1, stderr: "") }
        let flagged = list[i].isFlagged
        list[i].marked = false
        list[i].markedOutside = false
        list[i].why = nil
        trusted.append(id)
        return TrustResult(agent: agent, conversation: id, flagged: flagged)
    }
}

@MainActor @Suite struct ChatStoreTests {
    func waitForTurn(_ store: ChatStore) async {
        for _ in 0..<200 where store.isSending { try? await Task.sleep(for: .milliseconds(10)) }
    }

    @Test func choosingAnAgentOpensItsOngoingChat() async {
        let fake = FakeChat([Conversation(id: "wa", channel: "whatsapp"), Conversation(id: "slack1", source: "slack", messages: 3)])
        let store = ChatStore(backend: fake)
        await store.selectAgent("ada")
        // Not started yet: open and empty, and the first message starts it.
        #expect(store.isOngoing && store.canSend && store.problem == nil)
        #expect(store.transcript?.messages == [] && store.selected?.isDirect == true)

        store.send("Hello there")
        #expect(store.visiblePending?.text == "Hello there")
        await waitForTurn(store)
        #expect(store.isOngoing && store.conversations.first?.id == ChatStore.ongoing)
        #expect(store.transcript?.messages.map(\.content) == ["Hello there", "echo Hello there"])
        #expect(await fake.next == 0, "the ongoing chat is not a new conversation")

        // Another conversation, then back: the agent again opens the ongoing chat.
        await store.open("slack1")
        #expect(!store.isOngoing && !store.canSend)
        await store.selectAgent("ada")
        #expect(store.isOngoing && store.transcript?.messages.count == 2)
    }

    @Test func aNewConversationIsItsOwn() async {
        let fake = FakeChat()
        let store = ChatStore(backend: fake)
        await store.selectAgent("ada")
        await store.open(nil)
        #expect(store.canSend && store.selection == nil)
        store.send("A side question")
        await waitForTurn(store)
        #expect(store.selection == "api_1")
        #expect(store.transcript?.messages.map(\.content) == ["A side question", "echo A side question"])
        #expect(store.conversations.first?.id == "api_1" && store.conversations.first?.title == "A side question")

        store.send("Again")
        await waitForTurn(store)
        #expect(store.transcript?.messages.count == 4 && store.selection == "api_1")
    }

    @Test func channelConversationsTakeNoMessages() async {
        let fake = FakeChat([Conversation(id: "whatsapp-1", channel: "whatsapp"), Conversation(id: "swarm-bus-4", channel: "swarm"),
                             Conversation(id: "whatsapp-old")])
        let store = ChatStore(backend: fake)
        await store.selectAgent("ada")
        await store.open("whatsapp-1")
        #expect(!store.canSend && store.selected?.sourceLabel == "WhatsApp")
        await store.open("swarm-bus-4")
        #expect(!store.canSend && store.selected?.sourceLabel == "Between agents")
        // An older stormo gives no channel: its source decides.
        await store.open("whatsapp-old")
        #expect(store.canSend)
    }

    @Test func showingAnotherAgentsConversation() async {
        let fake = FakeChat([Conversation(id: "s", source: "slack")])
        let store = ChatStore(backend: fake)
        await store.selectAgent("ada")
        await store.show(agent: "bob", conversation: Conversation(id: "s", source: "slack"))
        #expect(store.agent == "bob" && store.selection == "s" && store.conversations.map(\.id) == ["s"])
        await store.selectAgent("bob")
        #expect(store.isOngoing)
    }

    @Test func anotherAgentsChannelConversationTakesNoMessagesWhileItsListLoads() async {
        let fake = FakeChat([Conversation(id: "wa", channel: "whatsapp")])
        let store = ChatStore(backend: fake)
        await store.selectAgent("ada")
        await fake.stop()
        // The list cannot be read: the overview's row still says where the conversation happens.
        await store.show(agent: "bob", conversation: Conversation(id: "wa", channel: "whatsapp"))
        #expect(store.selection == "wa" && !store.canSend)
        store.send("hello")
        #expect(!store.isSending)
        // A conversation nobody has described yet takes none either.
        await store.open("unknown")
        #expect(!store.canSend)
    }

    @Test func aVoiceNoteStaysWithItsReply() async throws {
        let fake = FakeChat()
        let store = ChatStore(backend: fake)
        await store.selectAgent("ada")
        store.send("say hi")
        await waitForTurn(store)
        store.send("plain")
        await waitForTurn(store)
        store.send("tell me")
        await waitForTurn(store)
        let rows = try #require(store.transcript?.messages)
        #expect(rows.count == 6)
        #expect(store.voiceNote(for: rows[1]) == ChatAudio(path: "/tmp/acme/.swarm/voice/6.mp3", withText: false))
        #expect(store.voiceNote(for: rows[0]) == nil && store.voiceNote(for: rows[3]) == nil)
        // Its reply reads apart from the row: the turn's last answer carries it.
        #expect(store.voiceNote(for: rows[5])?.path.hasSuffix("t.mp3") == true)

        await store.open(nil)
        #expect(store.voiceNote(for: rows[1]) == nil)
        await store.open(ChatStore.ongoing)
        #expect(store.voiceNote(for: rows[1]) != nil)
        await store.clear(ChatStore.ongoing)
        #expect(store.voiceNotes.isEmpty && store.isOngoing && store.transcript?.messages == [])
    }

    @Test func notRunningIsReported() async {
        let fake = FakeChat()
        let store = ChatStore(backend: fake)
        await store.selectAgent("ada")
        await fake.stop()
        store.send("Hi")
        await waitForTurn(store)
        #expect(store.problem?.kind == .notRunning)
        #expect(store.pending == nil)
    }

    @Test func trusting() async {
        let fake = FakeChat([Conversation(id: "a"), Conversation(id: "s", source: "slack", marked: true, markedOutside: true)])
        let store = ChatStore(backend: fake)
        await store.selectAgent("ada")
        #expect(store.conversations.last?.flagLabel == "Waiting for you")

        await fake.runTurn(in: "s")
        #expect(await !store.trust("s"))
        #expect(store.problem?.kind == .busy && store.problem?.message == "A turn is running in it; try again in a moment.")
        #expect(store.conversations.last?.isFlagged == true && store.trusting == nil)

        await fake.runTurn(in: nil)
        #expect(await store.trust("s"))
        #expect(store.problem == nil && store.conversations.last?.isFlagged == false)
        #expect(await fake.trusted == ["s"])
    }

    @Test func clearing() async {
        let fake = FakeChat([Conversation(id: "a"), Conversation(id: "b"), Conversation(id: "s", source: "slack")])
        let store = ChatStore(backend: fake)
        await store.selectAgent("ada")
        await store.open("a")
        await store.clear("a")
        // Back to the ongoing chat.
        #expect(store.isOngoing && store.conversations.map(\.id) == ["b", "s"])
        await store.open("b")
        await store.clearAll()
        #expect(store.isOngoing && store.conversations.map(\.id) == ["s"])
    }
}

@Suite struct RefreshScheduleTests {
    @Test func backsOffWhileNothingChanges() {
        var s = RefreshSchedule(fastest: .seconds(5), slowest: .seconds(30))
        #expect(s.delay == .seconds(5))
        var delays: [Duration] = []
        for _ in 0..<6 {
            s.record(changed: false)
            delays.append(s.delay)
        }
        #expect(delays == [.seconds(7.5), .seconds(11.25), .seconds(16.875), .seconds(25.3125), .seconds(30), .seconds(30)])
        s.record(changed: true)
        #expect(s.delay == .seconds(5))
        s.record(changed: false)
        s.reset()
        #expect(s.delay == .seconds(5))
    }

    @Test func aNudgeWaitsOnlyTheFastest() {
        var s = RefreshSchedule(fastest: .seconds(5), slowest: .seconds(30))
        for _ in 0..<5 { s.record(changed: false) }
        #expect(!s.isDue(since: .seconds(6), nudged: false))
        #expect(s.isDue(since: .seconds(6), nudged: true))
        #expect(!s.isDue(since: .seconds(2), nudged: true))
        #expect(s.isDue(since: .seconds(30), nudged: false))
    }

    @Test func sameRows() {
        let rows = [ChatMessage(id: "1", role: "user", content: "a"), ChatMessage(id: "2", role: "assistant", content: "b")]
        let t = Transcript(agent: "ada", id: "c", tip: "c", compacted: false, messages: rows)
        #expect(t.sameRows(as: t))
        var more = t
        more.messages.append(ChatMessage(id: "3", role: "user", content: "hola", source: "follow_up"))
        #expect(!t.sameRows(as: more))
        var moved = t
        moved.tip = "c2"
        #expect(!t.sameRows(as: moved))
        var compacted = t
        compacted.compacted = true
        #expect(!t.sameRows(as: compacted))
    }
}

@MainActor @Suite struct ChatRefreshTests {
    func store(_ fake: FakeChat) -> ChatStore {
        let store = ChatStore(backend: fake)
        store.refreshInterval = (.milliseconds(20), .milliseconds(40))
        store.isVisible = true
        return store
    }

    func running(_ id: String = "ada", seq: Int = 1) -> FleetAgent {
        FleetAgent(id: id, name: id, unit: "u", state: "running",
                   office: OfficeState(activity: "idle", phase: "", start: 0, end: nil, from: nil, slot: 0, label: "", working: false, seq: seq))
    }

    func wait(_ until: () async -> Bool) async {
        for _ in 0..<200 where !(await until()) { try? await Task.sleep(for: .milliseconds(10)) }
    }

    @Test func aFollowUpAppearsWithoutReopening() async {
        let fake = FakeChat([Conversation(id: ChatStore.ongoing)])
        let store = store(fake)
        await store.selectAgent("ada")
        store.observe(running())
        store.startRefreshing()
        defer { store.stopRefreshing() }
        let before = store.transcript
        try? await Task.sleep(for: .milliseconds(120))
        #expect(store.transcript == before, "nothing changed, nothing replaced")

        await fake.append(ChatStore.ongoing, ChatMessage(id: "9", role: "user", content: "Say hola", source: "follow_up"))
        await fake.append(ChatStore.ongoing, ChatMessage(id: "10", role: "assistant", content: "hola"))
        await wait { store.transcript?.messages.count == 2 }
        #expect(store.transcript?.messages.map(\.content) == ["Say hola", "hola"])
        #expect(store.transcript?.messages.first?.isFollowUp == true)
    }

    @Test func aReadWithTheSameRowsIsNotShown() async throws {
        let fake = FakeChat([Conversation(id: ChatStore.ongoing)])
        let store = ChatStore(backend: fake)
        await fake.append(ChatStore.ongoing, ChatMessage(id: "1", role: "user", content: "hi"))
        await store.selectAgent("ada")
        let shown = try #require(store.transcript)
        #expect(!store.apply(shown), "the same rows")
        var more = shown
        more.messages.append(ChatMessage(id: "2", role: "user", content: "hola", source: "follow_up"))
        #expect(store.apply(more) && store.transcript == more)
        #expect(!store.apply(more))
    }

    @Test func noReadsWhileHiddenOrStopped() async {
        let fake = FakeChat([Conversation(id: ChatStore.ongoing)])
        let store = store(fake)
        await store.selectAgent("ada")
        store.isVisible = false
        store.observe(running())
        store.startRefreshing()
        defer { store.stopRefreshing() }
        let opened = await fake.reads
        try? await Task.sleep(for: .milliseconds(150))
        #expect(await fake.reads == opened, "hidden")

        store.isVisible = true
        store.observe(FleetAgent(id: "ada", name: "ada", unit: "u", state: "stopped"))
        try? await Task.sleep(for: .milliseconds(150))
        #expect(await fake.reads == opened, "the agent is not running")

        store.observe(running())
        await wait { await fake.reads > opened }
        #expect(await fake.reads > opened)

        store.stopRefreshing()
        try? await Task.sleep(for: .milliseconds(30))
        let stopped = await fake.reads
        try? await Task.sleep(for: .milliseconds(150))
        #expect(await fake.reads == stopped, "stopped")
    }

    @Test func theFleetNudgesOnlyWhenTheAgentMoves() async {
        let store = ChatStore(backend: FakeChat())
        store.observe(running())
        #expect(!store.agentRunning && !store.nudged, "not the open agent")
        await store.selectAgent("ada")
        store.observe(running(seq: 1))
        #expect(store.agentRunning && !store.nudged, "the first look is not a change")
        store.observe(running(seq: 1))
        #expect(!store.nudged)
        store.observe(running(seq: 2))
        #expect(store.nudged)
        store.observe(running("bob"))
        #expect(!store.agentRunning)
    }
}

/// Agents' conversations in memory, by agent; an agent not listed is not running.
actor FakeFleetChat: ChatBackend {
    var lists: [String: [Conversation]]

    /// How long a read takes.
    var delay: Duration = .zero

    init(_ lists: [String: [Conversation]]) { self.lists = lists }

    func set(_ agent: String, _ list: [Conversation]?) { lists[agent] = list }
    func slow(_ d: Duration) { delay = d }

    func conversations(_ agent: String) async throws -> [Conversation] {
        if delay > .zero { try? await Task.sleep(for: delay) }
        guard let l = lists[agent] else { throw CLIError(code: "not_running", message: "\(agent): not running locally", status: 1, stderr: "") }
        return l
    }

    func transcript(_ agent: String, _ id: String) async throws -> Transcript { throw CLIError(code: "not_found", message: "", status: 1, stderr: "") }
    func newConversation(_ agent: String, title: String?) async throws -> Transcript { throw CLIError(code: "unsupported", message: "", status: 1, stderr: "") }
    func send(_ agent: String, session: String, message: String) async throws -> ChatReply { throw CLIError(code: "unsupported", message: "", status: 1, stderr: "") }
    func clearConversation(_ agent: String, _ id: String) async throws -> ClearResult { throw CLIError(code: "unsupported", message: "", status: 1, stderr: "") }
    func clearConversations(_ agent: String) async throws -> ClearResult { throw CLIError(code: "unsupported", message: "", status: 1, stderr: "") }
    func trust(agent: String, id: String) async throws -> TrustResult { throw CLIError(code: "unsupported", message: "", status: 1, stderr: "") }
}

@MainActor @Suite struct ChatMonitorTests {
    let fake = FakeFleetChat([
        "ada": [Conversation(id: "swarm-local", title: "Plans", lastActive: "2026-10-09T10:00:00Z", channel: "direct"),
                Conversation(id: "whatsapp-1", preview: "Quote for Lisbon", lastActive: "2026-10-09T12:00:00Z", marked: true, channel: "whatsapp")],
        "bob": [Conversation(id: "swarm-bus-2", preview: "Need a cover", lastActive: "2026-10-09T11:00:00Z", channel: "swarm"),
                Conversation(id: "cron_1", source: "cron", lastActive: "2026-10-09T09:00:00Z")],
    ])

    @Test func everyAgentNewestFirst() async {
        let monitor = ChatMonitor(backend: fake)
        await monitor.refresh(agents: ["ada", "bob", "cy"])
        #expect(monitor.rows.map(\.id) == ["ada/whatsapp-1", "bob/swarm-bus-2", "ada/swarm-local", "bob/cron_1"])
        #expect(monitor.unread == ["cy"] && monitor.flagged == 1)

        // An agent that stops answering keeps what it had; one no longer in the fleet goes.
        await fake.set("bob", nil)
        await monitor.refresh(agents: ["bob"])
        #expect(monitor.rows.map(\.id) == ["bob/swarm-bus-2", "bob/cron_1"] && monitor.unread == ["bob"])
    }

    @Test func filters() async {
        let monitor = ChatMonitor(backend: fake)
        await monitor.refresh(agents: ["ada", "bob"])
        let names = ["ada": "Ada", "bob": "Bob"]
        monitor.filter = ChatFilter(agent: "ada")
        #expect(monitor.filtered(names: names).map(\.id) == ["ada/whatsapp-1", "ada/swarm-local"])
        monitor.filter = ChatFilter(place: .swarm)
        #expect(monitor.filtered(names: names).map(\.id) == ["bob/swarm-bus-2"])
        monitor.filter = ChatFilter(place: .schedule)
        #expect(monitor.filtered(names: names).map(\.id) == ["bob/cron_1"], "an older stormo's cron row")
        monitor.filter = ChatFilter(flaggedOnly: true)
        #expect(monitor.filtered(names: names).map(\.id) == ["ada/whatsapp-1"])
        monitor.filter = ChatFilter(text: "lisbon quote")
        #expect(monitor.filtered(names: names).map(\.id) == ["ada/whatsapp-1"])
        monitor.filter = ChatFilter(text: "bob cover")
        #expect(monitor.filtered(names: names).map(\.id) == ["bob/swarm-bus-2"], "the agent's name counts")
        monitor.filter = ChatFilter()
        #expect(monitor.filtered(names: names).count == 4)
    }

    @Test func aReadAnsweredAfterTheInstanceChangedIsDropped() async {
        let monitor = ChatMonitor(backend: fake)
        monitor.use(fake, scope: "first")
        await fake.slow(.milliseconds(150))
        let late = Task { await monitor.refresh(agents: ["ada", "bob"]) }
        try? await Task.sleep(for: .milliseconds(30))
        monitor.use(FakeFleetChat([:]), scope: "second")
        await late.value
        #expect(monitor.rows.isEmpty, "the first instance's conversations stay out of the second's")
    }

    @Test func anOlderReadDoesNotOverwriteANewerOne() async {
        let monitor = ChatMonitor(backend: fake)
        await fake.slow(.milliseconds(150))
        let older = Task { await monitor.refresh(agents: ["ada", "bob"]) }
        try? await Task.sleep(for: .milliseconds(30))
        await fake.slow(.zero)
        await monitor.refresh(agents: ["bob"])
        await older.value
        #expect(monitor.rows.map(\.id) == ["bob/swarm-bus-2", "bob/cron_1"])
    }

    @Test func theOpenAgentsListIsTakenIn() async {
        let monitor = ChatMonitor(backend: fake)
        await monitor.refresh(agents: ["ada", "bob"])
        monitor.merge(agent: "ada", conversations: [Conversation(id: "swarm-local", lastActive: "2026-10-09T13:00:00Z", channel: "direct")])
        #expect(monitor.rows.map(\.id) == ["ada/swarm-local", "bob/swarm-bus-2", "bob/cron_1"] && monitor.flagged == 0)
    }
}
