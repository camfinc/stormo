import AppKit
import StormoKit
import SwiftUI

/// What the Chat section shows: one agent's chat, or every agent's conversations to look through.
enum ChatPane: Hashable {
    case all
    case agent(String)
}

/// Chat with an agent: choosing one opens your ongoing chat with it (ChatStore.ongoing). Its other
/// conversations (yours, its channels', its threads with other agents, its scheduled runs) open from
/// its Conversations menu, a new one from the compose button; All Chats lists every agent's at once,
/// filtered by agent, kind, flag and words. Clearing, trusting a flagged one, and the engine's
/// automatic compaction shown where it happened.
struct ChatView: View {
    @Environment(AppModel.self) private var model
    @State private var pane: ChatPane?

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
                    ChatSidebar(agents: agents, pane: $pane)
                        .frame(minWidth: 180, idealWidth: 210, maxWidth: 260, maxHeight: .infinity)
                    switch pane {
                    case .all:
                        AllChatsPane(pane: $pane)
                    case .agent:
                        TranscriptPane(context: .agent, pane: $pane)
                            .frame(minWidth: 420, maxWidth: .infinity, maxHeight: .infinity)
                    case nil:
                        ContentUnavailableView("Choose an agent", systemImage: "person.crop.circle")
                            .frame(minWidth: 420, maxWidth: .infinity, maxHeight: .infinity)
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .navigationTitle("Chat")
        .task(id: model.instances.active?.root) {
            store.use(model.cli, scope: model.instances.active?.root)
            model.chatMonitor.use(model.cli, scope: model.instances.active?.root)
            // Another instance: its agents, not the last one's.
            if store.agent == nil, pane != .all { pane = nil }
            pickPane()
            await openPane()
            // Once, for the sidebar's count of flagged conversations; All Chats keeps it current.
            await model.chatMonitor.refresh(agents: agents.map(\.id), quiet: true)
        }
        .onChange(of: model.pinned?.url) {
            store.backend = model.cli
            model.chatMonitor.backend = model.cli
        }
        .onChange(of: agents.map(\.id)) {
            pickPane()
            Task { await openPane() }
        }
        .onChange(of: pane) {
            if case .agent(let id) = pane { Task { await store.selectAgent(id) } }
        }
        // What the open agent's chat reads of its conversations (a clear, a trust) shows in All Chats too.
        .onChange(of: store.conversations) {
            if let a = store.agent { model.chatMonitor.merge(agent: a, conversations: store.conversations) }
        }
    }

    /// The chosen agent's chat, when the store holds another (a pane set again to the same value
    /// is no change onChange sees).
    private func openPane() async {
        if case .agent(let id) = pane, store.agent != id { await store.selectAgent(id) }
    }

    /// Opens the agent already chosen, else the first one on shift, once the fleet is known; an
    /// agent no longer in the fleet is let go.
    private func pickPane() {
        if case .agent(let id) = pane, !agents.contains(where: { $0.id == id }) { pane = nil }
        guard pane == nil, !agents.isEmpty else { return }
        #if DEBUG
        // STORMO_CHAT: all, an agent, or agent/conversation (opened once the agent's chat is up).
        if let s = ProcessInfo.processInfo.environment["STORMO_CHAT"], !s.isEmpty {
            let parts = s.split(separator: "/", maxSplits: 1).map(String.init)
            pane = parts[0] == "all" ? .all : .agent(parts[0])
            if parts.count == 2 {
                Task {
                    try? await Task.sleep(for: .seconds(3))
                    await store.open(parts[1])
                }
            }
            return
        }
        #endif
        if let id = store.agent, agents.contains(where: { $0.id == id }) {
            pane = .agent(id)
        } else if let first = agents.first(where: { $0.state == "running" }) ?? agents.first {
            pane = .agent(first.id)
        }
    }
}

// MARK: Sidebar

private struct ChatSidebar: View {
    @Environment(AppModel.self) private var model
    let agents: [FleetAgent]
    @Binding var pane: ChatPane?

    var body: some View {
        List(selection: $pane) {
            HStack(spacing: 8) {
                Image(systemName: "tray.full")
                    .foregroundStyle(.secondary)
                    .frame(width: 26)
                Text("All Chats").fontWeight(.medium)
                Spacer()
                if model.chatMonitor.flagged > 0 {
                        Text("\(model.chatMonitor.flagged)")
                            .font(.caption.weight(.semibold).monospacedDigit())
                            .padding(.horizontal, 6).padding(.vertical, 1)
                            .background(Color.orange.opacity(0.2), in: Capsule())
                            .foregroundStyle(.orange)
                            .help("Flagged conversations across the agents")
                }
            }
            .padding(.vertical, 3)
            .tag(ChatPane.all)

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
                    .tag(ChatPane.agent(a.id))
                }
            }
        }
        .listStyle(.sidebar)
    }
}

// MARK: All chats

/// Every agent's conversations, newest first, with filters; the chosen one opens beside the list.
private struct AllChatsPane: View {
    @Environment(AppModel.self) private var model
    @Binding var pane: ChatPane?

    private var monitor: ChatMonitor { model.chatMonitor }
    private var agents: [FleetAgent] { model.fleet.fleet?.agents ?? [] }

    var body: some View {
        HSplitView {
            VStack(spacing: 0) {
                filters
                Divider()
                list
                if !monitor.unread.isEmpty {
                    Divider()
                    Text("Not read: \(monitor.unread.map(name).formatted(.list(type: .and))) (not running or not answering)")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                        .padding(.horizontal, 12).padding(.vertical, 6)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            .frame(minWidth: 280, idealWidth: 340, maxWidth: 460, maxHeight: .infinity)
            TranscriptPane(context: .all, pane: $pane)
                .frame(minWidth: 380, maxWidth: .infinity, maxHeight: .infinity)
        }
        .background(WindowVisibility { monitor.isVisible = $0 })
        .task {
            await monitor.refresh(agents: agents.map(\.id))
            monitor.startRefreshing { [model] in model.fleet.fleet?.agents.map(\.id) ?? [] }
        }
        .onDisappear { monitor.stopRefreshing() }
    }

    private var filters: some View {
        @Bindable var monitor = monitor
        return VStack(spacing: 8) {
            HStack(spacing: 6) {
                TextField("Search conversations", text: $monitor.filter.text)
                    .textFieldStyle(.roundedBorder)
                if monitor.loading {
                    ProgressView().controlSize(.small)
                } else {
                    Button("Refresh", systemImage: "arrow.clockwise") {
                        Task { await monitor.refresh(agents: agents.map(\.id)) }
                    }
                    .labelStyle(.iconOnly)
                    .buttonStyle(.borderless)
                    .help("Read every agent's conversations again")
                }
            }
            HStack(spacing: 6) {
                Picker("Agent", selection: $monitor.filter.agent) {
                    Text("All agents").tag(String?.none)
                    Divider()
                    ForEach(agents) { a in Text(a.name).tag(Optional(a.id)) }
                }
                Picker("Kind", selection: $monitor.filter.place) {
                    Text("All kinds").tag(ChatPlace?.none)
                    Divider()
                    ForEach(ChatPlace.allCases, id: \.self) { p in
                        Label(p.label, systemImage: p.symbol).tag(Optional(p))
                    }
                }
                Toggle(isOn: $monitor.filter.flaggedOnly) {
                    Image(systemName: "flag.fill")
                }
                .toggleStyle(.button)
                .help("Flagged conversations only")
                Spacer(minLength: 0)
            }
            .labelsHidden()
            .controlSize(.small)
            .fixedSize(horizontal: false, vertical: true)
        }
        .padding(10)
    }

    @ViewBuilder
    private var list: some View {
        let names = Dictionary(agents.map { ($0.id, $0.name) }, uniquingKeysWith: { a, _ in a })
        let rows = monitor.filtered(names: names)
        if rows.isEmpty {
            ContentUnavailableView {
                Label(monitor.loading ? "Reading conversations…" : "No conversations", systemImage: "tray")
            } description: {
                if !monitor.filter.isEmpty && !monitor.loading {
                    Text("Nothing matches these filters.")
                }
            } actions: {
                if !monitor.filter.isEmpty && !monitor.loading {
                    Button("Clear Filters") { monitor.filter = ChatFilter() }
                }
            }
            .frame(maxHeight: .infinity)
        } else {
            List(selection: selection) {
                ForEach(rows) { r in
                    MonitorRow(row: r, agent: model.fleet.agent(r.agent), sending: model.chat.pending?.agent == r.agent && model.chat.pending?.conversation == r.conversation.id)
                        .tag(Optional(r.id))
                }
            }
            .listStyle(.inset)
        }
    }

    /// The open conversation, as a row id ("agent/conversation").
    private var selection: Binding<String?> {
        Binding(get: {
            guard let a = model.chat.agent, let c = model.chat.selection else { return nil }
            return "\(a)/\(c)"
        }, set: { id in
            guard let id, let r = monitor.rows.first(where: { $0.id == id }) else { return }
            Task { await model.chat.show(agent: r.agent, conversation: r.conversation.id) }
        })
    }

    private func name(_ id: String) -> String { model.fleet.agent(id)?.name ?? id }
}

private struct MonitorRow: View {
    let row: MonitoredConversation
    let agent: FleetAgent?
    let sending: Bool

    private var c: Conversation { row.conversation }

    var body: some View {
        HStack(alignment: .top, spacing: 8) {
            if let agent {
                AgentBadge(agent: agent, size: 24)
            } else {
                Image(systemName: "person.crop.circle").font(.title2).foregroundStyle(.secondary)
            }
            VStack(alignment: .leading, spacing: 2) {
                HStack(alignment: .firstTextBaseline) {
                    Text(agent?.name ?? row.agent).font(.caption.weight(.semibold))
                    Label(c.sourceLabel, systemImage: c.place.symbol)
                        .labelStyle(.titleAndIcon)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    Spacer(minLength: 4)
                    if sending {
                        ProgressView().controlSize(.mini)
                    } else if let d = c.activeDate {
                        Text(d, format: .relative(presentation: .numeric, unitsStyle: .narrow))
                            .font(.caption).foregroundStyle(.secondary)
                    }
                }
                Text(title).lineLimit(2)
                HStack(spacing: 6) {
                    Text("\(c.messages) message\(c.messages == 1 ? "" : "s")")
                    if c.compacted == true {
                        Image(systemName: "rectangle.compress.vertical")
                            .help("Compacted automatically: older turns are kept as a summary")
                    }
                    if c.isFlagged {
                        Spacer(minLength: 0)
                        FlagLabel(conversation: c)
                    }
                }
                .lineLimit(1)
                .font(.caption)
                .foregroundStyle(.secondary)
            }
        }
        .padding(.vertical, 3)
    }

    private var title: String {
        c.id == ChatStore.ongoing && c.title?.isEmpty != false ? "Ongoing chat" : c.displayTitle
    }
}

// MARK: Transcript

/// Where the transcript is shown: an agent's own chat, or beside All Chats.
enum TranscriptContext { case agent, all }

private struct TranscriptPane: View {
    @Environment(AppModel.self) private var model
    let context: TranscriptContext
    @Binding var pane: ChatPane?
    @State private var draft = ""
    @State private var trusting: Conversation?
    @State private var clearing: Conversation?
    @State private var clearingAll = false
    @FocusState private var composing: Bool

    var body: some View {
        let store = model.chat
        VStack(spacing: 0) {
            header(store)
            Divider()
            if context == .agent, store.agent != nil, !store.isOngoing {
                sideBar(store)
                Divider()
            }
            if let problem = store.problem {
                ProblemBanner(problem: problem, agent: store.agent)
                Divider()
            }
            messages(store)
            if store.agent != nil {
                Divider()
                composer(store)
            }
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
        .confirmationDialog(clearing?.id == ChatStore.ongoing ? "Start your chat with \(agentName) over?" : "Clear this conversation?",
                            isPresented: Binding(get: { clearing != nil }, set: { if !$0 { clearing = nil } }), presenting: clearing) { c in
            Button(c.id == ChatStore.ongoing ? "Start Over" : "Clear Conversation", role: .destructive) { Task { await store.clear(c.id) } }
        } message: { c in
            Text(clearMessage(c))
        }
        .confirmationDialog("Clear all your conversations with \(agentName)?", isPresented: $clearingAll) {
            Button("Clear All", role: .destructive) { Task { await store.clearAll() } }
        } message: {
            Text("Your ongoing chat and every other conversation you started from Stormo are deleted. WhatsApp chats, Slack threads, threads between agents and scheduled runs are kept. What \(agentName) learned stays.")
        }
    }

    /// The fleet's row for the open agent (polled every 2.5 s anyway).
    private var openAgent: FleetAgent? { model.chat.agent.flatMap { model.fleet.agent($0) } }

    private func clearMessage(_ c: Conversation) -> String {
        if c.id == ChatStore.ongoing {
            return "Your ongoing chat with \(agentName) is deleted and the next message starts it afresh. What it learned stays."
        }
        return c.isDirect
            ? "“\(c.displayTitle)” and its messages are deleted from \(agentName). What it learned stays."
            : "This \(c.sourceLabel) conversation is deleted from \(agentName)'s memory of it; the channel itself keeps its messages. A thread that continues starts with no history."
    }

    // MARK: Header

    private func header(_ store: ChatStore) -> some View {
        HStack(spacing: 10) {
            if let a = openAgent { AgentBadge(agent: a, size: 30) }
            VStack(alignment: .leading, spacing: 1) {
                Text(title(store)).font(.headline).lineLimit(1)
                subtitle(store).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            if store.transcript?.compacted == true {
                Label("Compacted", systemImage: "rectangle.compress.vertical")
                    .font(.caption)
                    .padding(.horizontal, 7).padding(.vertical, 3)
                    .background(.quaternary, in: Capsule())
                    .help("The conversation grew past the model's context threshold, so the agent automatically folded its older turns into a summary and carried on. Only the turns since then are shown.")
            }
            if context == .all || store.isOngoing { flag(store) }
            if store.loadingList || store.loadingTranscript { ProgressView().controlSize(.small) }
            if context == .agent {
                conversationsMenu(store)
                Button("New Conversation", systemImage: "square.and.pencil") { Task { await store.open(nil) } }
                    .labelStyle(.iconOnly)
                    .keyboardShortcut("n", modifiers: [.command, .shift])
                    .help("Start a separate conversation (⇧⌘N), apart from your ongoing chat")
                    .disabled(store.agent == nil)
            } else if let id = store.agent {
                Button("Chat with \(agentName)", systemImage: "bubble.left.and.bubble.right") { pane = .agent(id) }
                    .help("Open your ongoing chat with \(agentName)")
            }
            moreMenu(store)
        }
        .buttonStyle(.borderless)
        .padding(.horizontal, 14)
        .frame(height: 48)
    }

    private func title(_ store: ChatStore) -> String {
        guard store.agent != nil else { return "Chat" }
        if context == .agent { return agentName }
        if store.isOngoing { return "\(agentName) · Ongoing chat" }
        return "\(agentName) · \(store.selected?.displayTitle ?? "New conversation")"
    }

    @ViewBuilder
    private func subtitle(_ store: ChatStore) -> some View {
        if context == .agent, let a = openAgent {
            HStack(spacing: 4) {
                StateDot(agent: a)
                Text(store.isOngoing ? "\(a.statusLine) · your ongoing chat" : a.statusLine)
            }
        } else if let c = store.selected {
            Text(origin(c))
        }
    }

    /// Where a conversation is and when it began.
    private func origin(_ c: Conversation) -> String {
        guard let d = c.startedAt.flatMap(Date.init(chatTime:)) else { return c.sourceLabel }
        return "\(c.sourceLabel) · started \(d.formatted(date: .abbreviated, time: .shortened))"
    }

    /// The bar above a conversation other than the ongoing chat: the way back, and what this one is.
    private func sideBar(_ store: ChatStore) -> some View {
        HStack(spacing: 8) {
            Button {
                Task { await store.open(ChatStore.ongoing) }
            } label: {
                Label("Ongoing chat", systemImage: "chevron.backward")
            }
            .help("Back to your ongoing chat with \(agentName)")
            Divider().frame(height: 14)
            if let c = store.selected {
                Image(systemName: c.place.symbol).foregroundStyle(.secondary)
                Text(c.displayTitle).fontWeight(.medium).lineLimit(1)
                Text(origin(c)).foregroundStyle(.secondary).lineLimit(1)
            } else {
                Image(systemName: "square.and.pencil").foregroundStyle(.secondary)
                Text("New conversation").fontWeight(.medium)
                Text("separate from your ongoing chat").foregroundStyle(.secondary)
            }
            Spacer()
            flag(store)
        }
        .font(.callout)
        .buttonStyle(.borderless)
        .padding(.horizontal, 14).padding(.vertical, 6)
        .background(.quaternary.opacity(0.35))
    }

    @ViewBuilder
    private func flag(_ store: ChatStore) -> some View {
        if let c = store.selected, c.isFlagged {
            FlagLabel(conversation: c)
                .font(.caption)
                .padding(.horizontal, 7).padding(.vertical, 3)
                .background(Color.orange.opacity(0.12), in: Capsule())
            if store.trusting == c.id {
                ProgressView().controlSize(.small)
            } else {
                Button("Trust…") { trusting = c }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .disabled(store.trusting != nil)
                    .help("Clear the flag on this conversation")
            }
        }
    }

    /// The agent's other conversations, by kind, newest first; All Chats has them all.
    private func conversationsMenu(_ store: ChatStore) -> some View {
        let others = store.conversations.filter { $0.id != ChatStore.ongoing }
        let groups: [(String, [Conversation])] = [
            ("Your other conversations", others.filter(\.isDirect)),
            ("Channels", others.filter { [.whatsapp, .slack, .telegram, .other].contains($0.place) }),
            ("Between agents", others.filter { $0.place == .swarm }),
            ("Scheduled", others.filter { $0.place == .schedule }),
        ]
        return Menu {
            Toggle(isOn: Binding(get: { store.isOngoing }, set: { _ in Task { await store.open(ChatStore.ongoing) } })) {
                Label("Ongoing Chat with \(agentName)", systemImage: "bubble.left.and.bubble.right")
            }
            ForEach(groups, id: \.0) { name, list in
                if !list.isEmpty {
                    Section(name) {
                        ForEach(list.prefix(12)) { c in
                            Toggle(isOn: Binding(get: { store.selection == c.id }, set: { _ in Task { await store.open(c.id) } })) {
                                Label(menuTitle(c), systemImage: c.isFlagged ? "flag.fill" : c.place.symbol)
                            }
                        }
                    }
                }
            }
            Divider()
            Button("Show All of \(agentName)'s Conversations", systemImage: "tray.full") {
                model.chatMonitor.filter = ChatFilter(agent: store.agent)
                pane = .all
            }
        } label: {
            Label("Conversations", systemImage: "list.bullet.below.rectangle")
        }
        .menuIndicator(.visible)
        .fixedSize()
        .help("Open another of \(agentName)'s conversations: yours, its channels', its threads with other agents, its scheduled runs")
        .disabled(store.agent == nil)
    }

    private func menuTitle(_ c: Conversation) -> String {
        let title = c.displayTitle.count > 48 ? String(c.displayTitle.prefix(47)) + "…" : c.displayTitle
        guard let d = c.activeDate else { return title }
        return "\(title) — \(d.formatted(.relative(presentation: .numeric, unitsStyle: .narrow)))"
    }

    private func moreMenu(_ store: ChatStore) -> some View {
        Menu {
            Button("Refresh", systemImage: "arrow.clockwise") {
                Task {
                    await store.refreshList()
                    if let id = store.selection { await store.open(id) }
                }
            }
            if let c = store.selected, c.isFlagged {
                Button("Trust…", systemImage: "checkmark.shield") { trusting = c }
                    .disabled(store.trusting != nil)
            }
            Divider()
            if let c = store.selected, store.conversations.contains(where: { $0.id == c.id }) {
                Button(c.id == ChatStore.ongoing ? "Start Over…" : "Clear Conversation…", systemImage: "trash", role: .destructive) { clearing = c }
            }
            // Only a stormo that tells channels apart keeps WhatsApp chats and swarm threads on a
            // clear of all (docs/api.md); an older one would delete them too.
            if store.conversations.contains(where: { $0.channel != nil }) {
                Button("Clear All Your Conversations…", systemImage: "trash", role: .destructive) { clearingAll = true }
                    .disabled(!store.conversations.contains(where: \.isDirect))
            }
        } label: {
            Image(systemName: "ellipsis.circle")
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .fixedSize()
        .disabled(store.agent == nil)
    }

    // MARK: Messages

    @ViewBuilder
    private func messages(_ store: ChatStore) -> some View {
        if store.agent == nil {
            ContentUnavailableView(context == .all ? "Choose a conversation" : "Choose an agent",
                                   systemImage: context == .all ? "tray" : "person.crop.circle")
                .frame(maxHeight: .infinity)
        } else if store.loadingTranscript && store.transcript == nil {
            ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            let rows = store.transcript?.messages ?? []
            let pending = store.visiblePending
            if rows.isEmpty && pending == nil {
                ContentUnavailableView {
                    Label(emptyTitle(store), systemImage: "bubble.left.and.text.bubble.right")
                } description: {
                    Text(emptyDescription(store))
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

    private func emptyTitle(_ store: ChatStore) -> String {
        if store.isOngoing { return "Talk to \(agentName)" }
        return store.selection == nil ? "New conversation" : "No messages"
    }

    private func emptyDescription(_ store: ChatStore) -> String {
        if store.isOngoing {
            return "This is your ongoing chat with \(agentName): pick it up any time, here or with stormo chat. It compacts itself when it grows long. For a separate topic, start a new conversation (⇧⌘N)."
        }
        if store.selection == nil {
            return "A separate conversation with \(agentName), apart from your ongoing chat. It is kept until you clear it."
        }
        return "Nothing to show in this conversation yet."
    }

    // MARK: Composer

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
                Text(lockedLine(store.selected))
                Spacer()
                if let id = store.agent {
                    Button("Chat with \(agentName)") {
                        if pane == .agent(id) {
                            Task { await store.open(ChatStore.ongoing) }
                        } else {
                            pane = .agent(id)
                        }
                    }
                }
            }
            .font(.callout)
            .foregroundStyle(.secondary)
            .padding(12)
        }
    }

    private func lockedLine(_ c: Conversation?) -> String {
        switch c?.place {
        case .swarm?: "\(agentName) and another agent talk here; you can read along."
        case .schedule?: "A scheduled run of \(agentName)'s; you can read it here."
        case let p?: "This \(p.label) conversation belongs to its channel: \(agentName) answers there."
        case nil: "This conversation belongs to its channel."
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
