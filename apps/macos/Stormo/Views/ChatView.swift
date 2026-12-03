import AppKit
import StormoKit
import SwiftUI

/// Chat with an agent: its conversations (Slack threads and schedules read-only, direct ones to talk
/// in), clearing them, trusting a flagged one, and the engine's automatic compaction shown where it
/// happened.
struct ChatView: View {
    @Environment(AppModel.self) private var model

    private var store: ChatStore { model.chat }
    private var agents: [FleetAgent] { model.fleet.fleet?.agents ?? [] }

    var body: some View {
        Group {
            if !model.core.state.isRunning && agents.isEmpty {
                CoreNotRunningView()
            } else if agents.isEmpty {
                ContentUnavailableView("No agents yet", systemImage: "person.3",
                                       description: Text("Agents appear here once the core has polled the fleet."))
            } else {
                HSplitView {
                    ChatAgentList(agents: agents)
                        .frame(minWidth: 170, idealWidth: 200, maxWidth: 260, maxHeight: .infinity)
                    ConversationList()
                        .frame(minWidth: 220, idealWidth: 260, maxWidth: 360, maxHeight: .infinity)
                    TranscriptPane()
                        .frame(minWidth: 360, maxWidth: .infinity, maxHeight: .infinity)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .navigationTitle("Chat")
        .task(id: model.instances.active?.root) {
            store.use(model.cli, scope: model.instances.active?.root)
            await pickAgent()
        }
        .onChange(of: model.pinned?.url) { store.backend = model.cli }
        .onChange(of: agents.map(\.id)) { Task { await pickAgent() } }
    }

    /// Opens the first agent on shift once the fleet is known, if none is chosen.
    private func pickAgent() async {
        guard store.agent == nil, let first = agents.first(where: { $0.state == "running" }) ?? agents.first else { return }
        await store.selectAgent(first.id)
    }
}

// MARK: Agents

private struct ChatAgentList: View {
    @Environment(AppModel.self) private var model
    let agents: [FleetAgent]

    var body: some View {
        let store = model.chat
        List(selection: Binding(get: { store.agent }, set: { id in Task { await store.selectAgent(id) } })) {
            Section("Agents") {
                ForEach(agents) { a in
                    HStack(spacing: 8) {
                        AgentBadge(agent: a, size: 26)
                        VStack(alignment: .leading, spacing: 1) {
                            Text(a.name).fontWeight(.medium).lineLimit(1)
                            HStack(spacing: 4) {
                                StateDot(agent: a)
                                Text(a.statusLine).font(.caption).foregroundStyle(.secondary).lineLimit(1)
                            }
                        }
                    }
                    .padding(.vertical, 2)
                    .tag(Optional(a.id))
                }
            }
        }
        .listStyle(.sidebar)
    }
}

// MARK: Conversations

private struct ConversationList: View {
    @Environment(AppModel.self) private var model
    @State private var clearing: Conversation?
    @State private var clearingAll = false
    @State private var trusting: Conversation?

    var body: some View {
        let store = model.chat
        VStack(spacing: 0) {
            HStack {
                Text(agentName).font(.headline).lineLimit(1)
                Spacer()
                if store.loadingList { ProgressView().controlSize(.small) }
                Menu {
                    Button("Refresh", systemImage: "arrow.clockwise") { Task { await store.refreshList() } }
                    Divider()
                    Button("Clear All Direct Conversations…", systemImage: "trash", role: .destructive) { clearingAll = true }
                        .disabled(!store.conversations.contains(where: \.isDirect))
                } label: {
                    Image(systemName: "ellipsis.circle")
                }
                .menuStyle(.borderlessButton)
                .menuIndicator(.hidden)
                .fixedSize()
                .disabled(store.agent == nil)
                Button("New Conversation", systemImage: "square.and.pencil") { Task { await store.open(nil) } }
                    .labelStyle(.iconOnly)
                    .buttonStyle(.borderless)
                    .keyboardShortcut("n", modifiers: [.command, .shift])
                    .help("New conversation (⇧⌘N)")
                    .disabled(store.agent == nil)
            }
            .padding(.horizontal, 12)
            .frame(height: 38)
            Divider()
            list(store)
        }
        .confirmationDialog("Clear this conversation?", isPresented: Binding(get: { clearing != nil }, set: { if !$0 { clearing = nil } }), presenting: clearing) { c in
            Button("Clear Conversation", role: .destructive) { Task { await store.clear(c.id) } }
        } message: { c in
            Text(c.isDirect
                 ? "“\(c.displayTitle)” and its messages are deleted from \(agentName). What it learned stays."
                 : "This \(c.sourceLabel) conversation is deleted from \(agentName)'s memory of it; the channel itself keeps its messages. A thread that continues starts with no history.")
        }
        .confirmationDialog("Clear all direct conversations with \(agentName)?", isPresented: $clearingAll) {
            Button("Clear All", role: .destructive) { Task { await store.clearAll() } }
        } message: {
            Text("Every conversation started from Stormo is deleted. Slack threads and scheduled runs are kept.")
        }
        .trustConfirmation($trusting, agentName: agentName)
    }

    private var agentName: String {
        guard let id = model.chat.agent else { return "Conversations" }
        return model.fleet.fleet?.agents.first { $0.id == id }?.name ?? id
    }

    @ViewBuilder
    private func list(_ store: ChatStore) -> some View {
        if store.agent == nil {
            ContentUnavailableView("Choose an agent", systemImage: "person.crop.circle")
        } else if store.conversations.isEmpty && !store.loadingList {
            ContentUnavailableView {
                Label("No conversations", systemImage: "bubble.left.and.bubble.right")
            } description: {
                Text(store.problem?.kind == .notRunning ? "Start the agent to see its conversations." : "Write a message to start one.")
            }
        } else {
            List(selection: Binding(get: { store.selection }, set: { id in Task { await store.open(id) } })) {
                ForEach(store.conversations) { c in
                    ConversationRow(conversation: c, sending: store.pending?.conversation == c.id || store.trusting == c.id)
                        .tag(Optional(c.id))
                        .contextMenu {
                            if c.isFlagged {
                                Button("Trust…", systemImage: "checkmark.shield") { trusting = c }
                                    .disabled(store.trusting != nil)
                                Divider()
                            }
                            Button("Clear Conversation…", systemImage: "trash", role: .destructive) { clearing = c }
                        }
                }
            }
            .listStyle(.inset)
            .onDeleteCommand { if let c = store.selected { clearing = c } }
        }
    }
}

private struct ConversationRow: View {
    let conversation: Conversation
    let sending: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            HStack(alignment: .firstTextBaseline) {
                Text(conversation.displayTitle).fontWeight(.medium).lineLimit(1)
                Spacer(minLength: 4)
                if sending {
                    ProgressView().controlSize(.mini)
                } else if let d = conversation.activeDate {
                    Text(d, format: .relative(presentation: .numeric, unitsStyle: .narrow))
                        .font(.caption).foregroundStyle(.secondary)
                }
            }
            HStack(spacing: 6) {
                Label(conversation.sourceLabel, systemImage: symbol)
                    .labelStyle(.titleAndIcon)
                Text("\(conversation.messages) message\(conversation.messages == 1 ? "" : "s")")
                if conversation.compacted == true {
                    Image(systemName: "rectangle.compress.vertical")
                        .help("Compacted automatically: older turns are kept as a summary")
                }
                if conversation.isFlagged {
                    Spacer(minLength: 0)
                    FlagLabel(conversation: conversation)
                }
            }
            .lineLimit(1)
            .font(.caption)
            .foregroundStyle(.secondary)
        }
        .padding(.vertical, 3)
    }

    private var symbol: String {
        switch conversation.source {
        case nil, "api_server": "bubble.left"
        case "cron": "clock"
        case "slack": "number"
        default: "antenna.radiowaves.left.and.right"
        }
    }
}

// MARK: Transcript

private struct TranscriptPane: View {
    @Environment(AppModel.self) private var model
    @State private var draft = ""
    @State private var trusting: Conversation?
    @FocusState private var composing: Bool

    var body: some View {
        let store = model.chat
        VStack(spacing: 0) {
            header(store)
            Divider()
            if let problem = store.problem {
                ProblemBanner(problem: problem, agent: store.agent)
                Divider()
            }
            messages(store)
            Divider()
            composer(store)
        }
        .background(.background)
        .onChange(of: store.selection) { composing = true }
        // A follow-up the agent set itself, or a turn from elsewhere, lands in the open
        // conversation later: re-read it while it is on screen (ChatStore.startRefreshing).
        .background(WindowVisibility { store.isVisible = $0 })
        .onAppear { store.startRefreshing() }
        .onDisappear {
            store.stopRefreshing()
            VoicePlayer.shared.stop()
        }
        .onChange(of: openAgent, initial: true) { store.observe(openAgent) }
        .trustConfirmation($trusting, agentName: agentName)
    }

    /// The fleet's row for the open agent (polled every 2.5 s anyway).
    private var openAgent: FleetAgent? { model.chat.agent.flatMap { model.fleet.agent($0) } }

    private func header(_ store: ChatStore) -> some View {
        HStack(spacing: 8) {
            VStack(alignment: .leading, spacing: 1) {
                Text(store.selected?.displayTitle ?? "New conversation").font(.headline).lineLimit(1)
                if let c = store.selected, let d = c.startedAt.flatMap(Date.init(chatTime:)) {
                    Text("\(c.sourceLabel) · started \(d.formatted(date: .abbreviated, time: .shortened))")
                        .font(.caption).foregroundStyle(.secondary)
                }
            }
            Spacer()
            if store.transcript?.compacted == true {
                Label("Compacted", systemImage: "rectangle.compress.vertical")
                    .font(.caption)
                    .padding(.horizontal, 7).padding(.vertical, 3)
                    .background(.quaternary, in: Capsule())
                    .help("The conversation grew past the model's context threshold, so the agent automatically folded its older turns into a summary and carried on. Only the turns since then are shown.")
            }
            if let c = store.selected, c.isFlagged {
                FlagLabel(conversation: c)
                    .font(.caption)
                    .padding(.horizontal, 7).padding(.vertical, 3)
                    .background(Color.orange.opacity(0.12), in: Capsule())
                if store.trusting == c.id {
                    ProgressView().controlSize(.small)
                } else {
                    Button("Trust…") { trusting = c }
                        .controlSize(.small)
                        .disabled(store.trusting != nil)
                        .help("Clear the flag on this conversation")
                }
            }
        }
        .padding(.horizontal, 14)
        .frame(height: 38)
    }

    @ViewBuilder
    private func messages(_ store: ChatStore) -> some View {
        if store.agent == nil {
            ContentUnavailableView("Choose an agent", systemImage: "person.crop.circle")
                .frame(maxHeight: .infinity)
        } else if store.loadingTranscript && store.transcript == nil {
            ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            let rows = store.transcript?.messages ?? []
            let pending = store.visiblePending
            if rows.isEmpty && pending == nil {
                ContentUnavailableView {
                    Label(store.selection == nil ? "New conversation" : "No messages", systemImage: "bubble.left.and.text.bubble.right")
                } description: {
                    Text(store.selection == nil ? "Write to \(agentName) below. The conversation is kept by the agent until you clear it, and compacted automatically when it grows long." : "Nothing to show in this conversation yet.")
                }
                .frame(maxHeight: .infinity)
            } else {
                ScrollViewReader { proxy in
                    ScrollView {
                        LazyVStack(alignment: .leading, spacing: 10) {
                            if store.transcript?.compacted == true {
                                CompactionMarker()
                            }
                            ForEach(rows) { m in
                                MessageRow(message: m, agentName: agentName, audio: store.voiceNote(for: m))
                            }
                            if let pending, !rows.contains(where: { $0.isUser && $0.content == pending.text }) {
                                MessageRow(message: ChatMessage(id: "pending", role: "user", content: pending.text), agentName: agentName)
                            }
                            if let pending {
                                ThinkingRow(name: agentName, since: pending.started) { store.cancelSend() }
                            }
                            Color.clear.frame(height: 1).id("bottom")
                        }
                        .padding(14)
                        .textSelection(.enabled)
                    }
                    .defaultScrollAnchor(.bottom)
                    .onChange(of: rows.count) { withAnimation { proxy.scrollTo("bottom", anchor: .bottom) } }
                    .onChange(of: pending?.text) { withAnimation { proxy.scrollTo("bottom", anchor: .bottom) } }
                }
            }
        }
    }

    @ViewBuilder
    private func composer(_ store: ChatStore) -> some View {
        if store.canSend {
            HStack(alignment: .bottom, spacing: 8) {
                TextField("Message \(agentName)", text: $draft, axis: .vertical)
                    .textFieldStyle(.plain)
                    .lineLimit(1...8)
                    .focused($composing)
                    .onSubmit(send)
                    .padding(.horizontal, 10).padding(.vertical, 7)
                    .background(.quaternary.opacity(0.6), in: RoundedRectangle(cornerRadius: 9))
                    .disabled(store.agent == nil)
                Button(action: send) {
                    Image(systemName: "arrow.up.circle.fill").font(.title2)
                }
                .buttonStyle(.borderless)
                .keyboardShortcut(.return, modifiers: .command)
                .disabled(!canSubmit(store))
                .help("Send (Return; ⌥Return for a new line)")
            }
            .padding(10)
        } else {
            HStack {
                Image(systemName: "lock")
                Text("This \(store.selected?.sourceLabel ?? "") conversation belongs to its channel. Reply there, or start a new conversation here.")
                Spacer()
                Button("New Conversation") { Task { await store.open(nil) } }
            }
            .font(.callout)
            .foregroundStyle(.secondary)
            .padding(12)
        }
    }

    private func canSubmit(_ store: ChatStore) -> Bool {
        store.agent != nil && !store.isSending && !draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private func send() {
        let store = model.chat
        guard canSubmit(store) else { return }
        store.backend = model.cli
        store.send(draft)
        draft = ""
    }

    private var agentName: String {
        guard let id = model.chat.agent else { return "the agent" }
        return model.fleet.fleet?.agents.first { $0.id == id }?.name ?? id
    }
}

private struct MessageRow: View {
    let message: ChatMessage
    let agentName: String
    /// The voice note the agent answered with (only the app's own turns carry one).
    var audio: ChatAudio?
    @State private var expanded = false

    var body: some View {
        if message.isTool {
            tool
        } else if message.isFollowUp {
            followUp
        } else if message.isUser {
            HStack {
                Spacer(minLength: 60)
                Text(markdown)
                    .padding(.horizontal, 12).padding(.vertical, 8)
                    .background(Color.accentColor.opacity(0.18), in: RoundedRectangle(cornerRadius: 12))
            }
        } else {
            VStack(alignment: .leading, spacing: 3) {
                Text(agentName).font(.caption).foregroundStyle(.secondary)
                if let audio {
                    voiceNote(audio)
                } else {
                    Text(markdown)
                        .padding(.horizontal, 12).padding(.vertical, 8)
                        .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 12))
                }
            }
            .padding(.trailing, 60)
        }
    }

    /// A reply spoken as a voice note: its player, then its text, or (a note sent alone) the
    /// transcript folded away.
    private func voiceNote(_ audio: ChatAudio) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            AudioClip(url: audio.url)
            if audio.withText {
                Text(markdown)
            } else if !message.content.isEmpty {
                DisclosureGroup(isExpanded: $expanded) {
                    Text(markdown).font(.callout).foregroundStyle(.secondary)
                } label: {
                    Text("Transcript").font(.caption).foregroundStyle(.secondary)
                }
            }
        }
        .padding(.horizontal, 12).padding(.vertical, 8)
        .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 12))
    }

    /// A follow-up the agent set itself coming due: its runtime wrote this input, not the owner.
    private var followUp: some View {
        VStack(spacing: 3) {
            Label("Follow-up", systemImage: "clock.arrow.circlepath")
                .font(.caption.weight(.medium))
            Text(markdown)
                .font(.callout)
                .multilineTextAlignment(.center)
        }
        .foregroundStyle(.secondary)
        .frame(maxWidth: .infinity)
        .padding(.horizontal, 40)
        .help(followUpHelp)
    }

    private var followUpHelp: String {
        let when = message.date.map { " at \($0.formatted(date: .omitted, time: .shortened))" } ?? ""
        return "A follow-up \(agentName) scheduled for itself came due\(when). This is the reminder it left, not a message from you."
    }

    /// A tool call (the assistant asking) or its output, folded to one line.
    private var tool: some View {
        VStack(alignment: .leading, spacing: 4) {
            Button {
                expanded.toggle()
            } label: {
                HStack(spacing: 5) {
                    Image(systemName: message.role == "tool" ? "arrow.turn.down.right" : "wrench.and.screwdriver")
                    Text(toolLine).lineLimit(1)
                    if !message.content.isEmpty {
                        Image(systemName: expanded ? "chevron.down" : "chevron.right").font(.caption2)
                    }
                }
                .font(.caption)
                .foregroundStyle(.secondary)
            }
            .buttonStyle(.plain)
            .disabled(message.content.isEmpty)
            if expanded {
                Text(message.content)
                    .font(.caption.monospaced())
                    .padding(8)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(.quaternary.opacity(0.4), in: RoundedRectangle(cornerRadius: 6))
            }
        }
    }

    private var toolLine: String {
        if message.role == "tool" { return "\(message.tool ?? "tool") returned" }
        let names = message.tools ?? []
        return names.isEmpty ? "Used a tool" : "Using \(names.joined(separator: ", "))"
    }

    private var markdown: AttributedString {
        (try? AttributedString(markdown: message.content, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)))
            ?? AttributedString(message.content)
    }
}

/// A flagged conversation's flag: "Flagged", or "Waiting for you" when only a person can clear it,
/// with the reason as its tooltip.
private struct FlagLabel: View {
    let conversation: Conversation

    var body: some View {
        if let label = conversation.flagLabel {
            Label(label, systemImage: conversation.waitsForPerson ? "hand.raised.fill" : "flag.fill")
                .labelStyle(.titleAndIcon)
                .foregroundStyle(.orange)
                .fixedSize()
                .help(conversation.flagHelp)
        }
    }
}

extension View {
    /// Asks before the owner trusts a flagged conversation (ChatStore.trust): why it is flagged, and
    /// that trusting clears it until something new from outside flags it again.
    fileprivate func trustConfirmation(_ conversation: Binding<Conversation?>, agentName: String) -> some View {
        modifier(TrustConfirmation(conversation: conversation, agentName: agentName))
    }
}

private struct TrustConfirmation: ViewModifier {
    @Environment(AppModel.self) private var model
    @Binding var conversation: Conversation?
    let agentName: String

    func body(content: Content) -> some View {
        content.confirmationDialog("Trust this conversation?",
                                   isPresented: Binding(get: { conversation != nil }, set: { if !$0 { conversation = nil } }),
                                   presenting: conversation) { c in
            Button("Trust Conversation") { Task { await model.chat.trust(c.id) } }
        } message: { c in
            Text("“\(c.displayTitle)”\n\n\(c.trustExplanation(agent: agentName))")
        }
    }
}

private struct ThinkingRow: View {
    let name: String
    let since: Date
    let cancel: () -> Void

    var body: some View {
        HStack(spacing: 8) {
            ProgressView().controlSize(.small)
            TimelineView(.periodic(from: since, by: 1)) { context in
                Text("\(name) is working · \(Duration.seconds(context.date.timeIntervalSince(since)).formatted(.time(pattern: .minuteSecond)))")
                    .monospacedDigit()
            }
            .font(.callout)
            .foregroundStyle(.secondary)
            Button("Stop waiting", action: cancel)
                .buttonStyle(.link)
                .font(.callout)
        }
    }
}

private struct CompactionMarker: View {
    var body: some View {
        HStack(spacing: 8) {
            VStack { Divider() }
            Label("Earlier turns compacted into a summary", systemImage: "rectangle.compress.vertical")
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize()
            VStack { Divider() }
        }
        .help("The agent compacts a conversation automatically when it nears the model's context limit. It still remembers the summary.")
    }
}

private struct ProblemBanner: View {
    @Environment(AppModel.self) private var model
    let problem: ChatProblem
    let agent: String?

    var body: some View {
        HStack(spacing: 8) {
            if problem.kind == .starting {
                ProgressView().controlSize(.small)
            } else {
                Image(systemName: problem.kind == .busy ? "hourglass" : "exclamationmark.triangle.fill")
                    .foregroundStyle(problem.kind == .busy ? Color.secondary : Color.orange)
            }
            Text(message).font(.callout).lineLimit(3)
            Spacer()
            if problem.kind == .starting {
                EmptyView()
            } else if problem.kind == .notRunning, let agent {
                Button("Start Agent") {
                    Task {
                        await model.run("start", agents: [agent])
                        model.chat.problem = nil
                        await model.chat.refreshList()
                    }
                }
                .disabled(model.cli == nil)
            } else {
                Button("Retry") {
                    Task {
                        model.chat.problem = nil
                        await model.chat.refreshList()
                        if let id = model.chat.selection { await model.chat.open(id) }
                    }
                }
            }
            Button("Dismiss", systemImage: "xmark") { model.chat.problem = nil }
                .labelStyle(.iconOnly)
                .buttonStyle(.borderless)
        }
        .padding(.horizontal, 14).padding(.vertical, 8)
        .background(problem.kind == .starting ? Color.secondary.opacity(0.08) : Color.orange.opacity(0.08))
    }

    private var message: String {
        guard problem.kind == .starting else { return problem.message }
        let name = agent.flatMap { model.fleet.agent($0)?.name } ?? "The agent"
        return "\(name) is still starting up. The chat connects on its own as soon as it's ready."
    }
}

/// Reports whether the window holding it can be seen: not minimized, hidden, on another Space or
/// fully covered (its occlusion state).
private struct WindowVisibility: NSViewRepresentable {
    let changed: (Bool) -> Void

    func makeNSView(context: Context) -> Watcher { Watcher(changed: changed) }

    func updateNSView(_ view: Watcher, context: Context) { view.changed = changed }

    final class Watcher: NSView {
        var changed: (Bool) -> Void

        init(changed: @escaping (Bool) -> Void) {
            self.changed = changed
            super.init(frame: .zero)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

        // A selector observer is dropped when the view goes; a move to another window drops it here.
        override func viewWillMove(toWindow next: NSWindow?) {
            super.viewWillMove(toWindow: next)
            if let window { NotificationCenter.default.removeObserver(self, name: NSWindow.didChangeOcclusionStateNotification, object: window) }
        }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            if let window {
                NotificationCenter.default.addObserver(self, selector: #selector(occlusionChanged), name: NSWindow.didChangeOcclusionStateNotification, object: window)
            }
            occlusionChanged()
        }

        @objc private func occlusionChanged() { changed(window?.occlusionState.contains(.visible) ?? false) }
    }
}
