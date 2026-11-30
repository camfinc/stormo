import StormoKit
import SwiftUI

enum SidebarItem: String, CaseIterable, Identifiable {
    case office, agents, units, files, tables, review, chat, providers, capabilities, core
    var id: String { rawValue }

    var title: String {
        switch self {
        case .office: "Office"
        case .agents: "Agents"
        case .units: "Units"
        case .files: "Files"
        case .tables: "Tables"
        case .review: "Review"
        case .chat: "Chat"
        case .providers: "Providers"
        case .capabilities: "Capabilities"
        case .core: "Core"
        }
    }

    var symbol: String {
        switch self {
        case .office: "building.2"
        case .agents: "person.3"
        case .units: "rectangle.3.group"
        case .files: "folder"
        case .tables: "tablecells"
        case .review: "checklist"
        case .chat: "bubble.left.and.text.bubble.right"
        case .providers: "cpu"
        case .capabilities: "shippingbox"
        case .core: "server.rack"
        }
    }
}

struct MainView: View {
    @Environment(AppModel.self) private var model
    @State private var section: SidebarItem? = Self.initialSection
    @State private var importing = false
    @State private var creating = false

    var body: some View {
        @Bindable var model = model
        Group {
            if model.instances.active == nil {
                WelcomeView(newInstance: { creating = true }, openInstance: { importing = true })
            } else {
                NavigationSplitView {
                    List(SidebarItem.allCases, selection: $section) { s in
                        Label(s.title, systemImage: s.symbol)
                            .badge(s == .review ? model.fleet.summary.toReview : 0)
                            .tag(s)
                    }
                    .navigationSplitViewColumnWidth(min: 160, ideal: 190)
                } detail: {
                    switch section ?? .agents {
                    case .office: OfficeView()
                    case .agents: AgentsView()
                    case .units: UnitsView()
                    case .files: FilesView()
                    case .tables: TablesView()
                    case .review: ReviewSectionView()
                    case .chat: ChatView()
                    case .providers: ProvidersView()
                    case .capabilities: CapabilitiesSection()
                    case .core: CoreView()
                    }
                }
                .toolbar { MainToolbar(newInstance: { creating = true }, openInstance: { importing = true }) }
            }
        }
        .frame(minWidth: 820, minHeight: 520)
        .focusedSceneValue(\.openInstance, { importing = true })
        .focusedSceneValue(\.newInstance, { creating = true })
        .sheet(isPresented: $creating) { NewInstanceSheet().environment(model) }
        .sheet(isPresented: $model.connectingRemote) { RemoteCoreSheet().environment(model) }
        .alert("Change production?", isPresented: Binding(get: { model.pendingConfirm != nil }, set: { if !$0 { model.pendingConfirm = nil } }),
               presenting: model.pendingConfirm) { p in
            Button("\(p.action.capitalized) \(p.agent)", role: .destructive) {
                Task { await model.runRemote(p.action, agents: [p.agent], placement: p.placement, confirm: true) }
            }
            Button("Cancel", role: .cancel) {}
        } message: { p in
            Text("The core will run, on \(p.placement ?? "its placement"):\n\n" + p.plan.joined(separator: "\n"))
        }
        .fileImporter(isPresented: $importing, allowedContentTypes: [.folder]) { result in
            if case .success(let url) = result { Task { await model.open(folder: url) } }
        }
        .alert("Stormo", isPresented: Binding(get: { model.failure != nil }, set: { if !$0 { model.failure = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(model.failure ?? "")
        }
        .alert(missingTitle, isPresented: Binding(get: { model.missingSecrets != nil }, set: { if !$0 { model.missingSecrets = nil } }), presenting: model.missingSecrets) { m in
            Button("Open Agent Settings") {
                model.agentToEdit = m.agent
                section = .agents
            }
            .keyboardShortcut(.defaultAction)
            Button("Cancel", role: .cancel) {}
        } message: { m in
            Text(missingMessage(m))
        }
    }
}

extension MainView {
    private func agentName(_ id: String) -> String { model.fleet.agent(id)?.name ?? id }

    private var missingTitle: String {
        guard let m = model.missingSecrets else { return "" }
        return "\(agentName(m.agent)) can't start yet"
    }

    private func missingMessage(_ m: MissingSecrets) -> String {
        let count = m.names.count == 1 ? "a secret value that isn't" : "\(m.names.count) secret values that aren't"
        return "\(agentName(m.agent)) needs \(count) set on this Mac:\n\n"
            + m.names.joined(separator: "\n")
            + "\n\nAdd them under Secret values in the agent's settings, then start it again."
    }

    static var initialSection: SidebarItem {
        #if DEBUG
        if let s = ProcessInfo.processInfo.environment["STORMO_SECTION"].flatMap(SidebarItem.init(rawValue:)) { return s }
        #endif
        return .office
    }
}

struct MainToolbar: ToolbarContent {
    @Environment(AppModel.self) private var model
    let newInstance: () -> Void
    let openInstance: () -> Void

    var body: some ToolbarContent {
        ToolbarItem(placement: .navigation) {
            Menu {
                ForEach(model.instances.instances) { record in
                    Button(record.name) { Task { await model.activate(record) } }
                }
                Divider()
                Button("New Instance…", action: newInstance)
                Button("Open Instance…", action: openInstance)
                Button("Connect to Remote Core…") { model.connectingRemote = true }
            } label: {
                Label(model.instances.active?.name ?? "Instance", systemImage: "square.stack.3d.up")
                    .labelStyle(.titleAndIcon)
            }
        }
        ToolbarItem(placement: .status) {
            if let activity = model.activity {
                HStack(spacing: 6) {
                    ProgressView().controlSize(.small)
                    Text(activity).font(.callout).foregroundStyle(.secondary).lineLimit(1)
                }
            } else {
                CoreStatusBadge(state: model.core.state)
                    .padding(.horizontal, 8)
            }
        }
        ToolbarItem(placement: .primaryAction) {
            // A remote core is started and stopped where it runs.
            if model.instances.active?.isRemote != true { CoreToggleButton() }
        }
    }
}

struct CoreToggleButton: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        switch model.core.state {
        case .running:
            if model.core.isOutdated(comparedTo: model.pinned?.info) {
                RestartCoreButton(title: "Restart Core to Update")
            } else {
                Button("Stop Core", systemImage: "stop.circle") { Task { await model.stopCore() } }
            }
        case .down:
            Button("Start Core", systemImage: "play.circle") { Task { await model.startCore() } }
                .disabled(model.cli == nil)
        case .incompatible:
            RestartCoreButton(title: "Restart Core")
        case .starting, .stopping:
            ProgressView().controlSize(.small)
        default:
            EmptyView()
        }
    }
}

/// core down + core up with the pinned binary: how a too-old or outdated core gets replaced.
struct RestartCoreButton: View {
    @Environment(AppModel.self) private var model
    var title = "Restart Core"

    var body: some View {
        Button(title, systemImage: "arrow.clockwise.circle") { Task { await model.restartCore() } }
            .disabled(model.cli == nil)
            .help("Stops the core and starts it again with \(model.pinned?.resolved.lastPathComponent ?? "the pinned stormo"). Agents keep running; model calls pause for a few seconds.")
    }
}

struct CoreStatusBadge: View {
    let state: CoreState

    var body: some View {
        Label {
            Text(text)
        } icon: {
            Circle().fill(color).frame(width: 10, height: 10)
        }
        .labelStyle(.titleAndIcon)
        .font(.body)
        .foregroundStyle(.secondary)
    }

    private var text: String {
        switch state {
        case .unknown: "Checking core…"
        case .down: "Core stopped"
        case .starting: "Starting core…"
        case .stopping: "Stopping core…"
        case .running: "Core running"
        case .otherInstance(let c): "Core belongs to \(c.instance.name)"
        case .incompatible(let v, _): v.map { "Core \($0) is too old" } ?? "Core is too old"
        }
    }

    private var color: Color {
        switch state {
        case .running: .green
        case .starting, .stopping, .unknown: .yellow
        case .down: .secondary
        case .otherInstance, .incompatible: .orange
        }
    }
}

struct WelcomeView: View {
    let newInstance: () -> Void
    let openInstance: () -> Void

    var body: some View {
        ContentUnavailableView {
            Label("Welcome to Stormo", systemImage: "tornado")
        } description: {
            Text("Create an instance for your organisation's agents, or open one you already have (a folder with a stormo.yaml).")
        } actions: {
            Button("New Instance…", action: newInstance)
                .buttonStyle(.borderedProminent)
            Button("Open Instance…", action: openInstance)
        }
    }
}

