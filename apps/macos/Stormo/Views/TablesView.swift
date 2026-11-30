import StormoKit
import SwiftUI

/// The agents' shared tables (`tables:` in each agent.yaml) as far as their access lets people
/// reach them: one table's rows at a time, sorted, filtered and paged by the core; rows added,
/// edited and deleted where people may write; the agents' proposals to add, change or remove a
/// table, decided here; and the core's snapshots of tables.db and its retired tables. Through the
/// core's /api/tables with the owner's (or a personal) token; nothing is cached.
struct TablesView: View {
    @Environment(AppModel.self) private var model
    @State private var selection: TablesSelection?
    @State private var showingBackups = false
    @State private var showingRetired = false
    @State private var snapshot: SnapshotOutcome?

    private var store: TablesStore { model.tables }

    struct SnapshotOutcome: Identifiable {
        let id = UUID()
        let title: String
        let message: String
    }

    var body: some View {
        Group {
            if !model.core.state.isRunning {
                ContentUnavailableView("Core stopped", systemImage: "server.rack", description: Text("Start the core to see the agents' shared tables."))
            } else if store.unsupported {
                ContentUnavailableView("No Tables Yet", systemImage: "tablecells", description: Text(TablesStore.noTablesAPI))
            } else if !store.loaded, let problem = store.problem {
                ContentUnavailableView("Can't load the tables", systemImage: "exclamationmark.triangle", description: Text(problem))
            } else if !store.loaded {
                ProgressView()
            } else if store.tables.isEmpty && store.proposals.isEmpty {
                ContentUnavailableView("No shared tables", systemImage: "tablecells",
                                       description: Text("Agents keep tables under tables: in their agent.yaml, or propose them. The ones whose access reaches people show up here."))
            } else {
                VStack(spacing: 0) {
                    if let problem = store.problem {
                        // A later read failed: what is shown is from the last one that worked.
                        Label(problem, systemImage: "exclamationmark.triangle.fill")
                            .foregroundStyle(.red).font(.callout)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(.horizontal, 12).padding(.vertical, 6)
                        Divider()
                    }
                    HSplitView {
                        TablesSidebar(selection: $selection)
                            .frame(minWidth: 220, idealWidth: 260, maxWidth: 360, maxHeight: .infinity)
                        detail
                            .frame(minWidth: 440, maxWidth: .infinity, maxHeight: .infinity)
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                }
            }
        }
        .navigationTitle("Tables")
        .toolbar {
            ToolbarItem {
                Menu {
                    Button("Snapshot Now") { Task { await takeSnapshot() } }
                        .disabled(store.busy.contains("snapshot"))
                    Button("Backups…") { showingBackups = true }
                    Divider()
                    Button("Retired Tables…") { showingRetired = true }
                } label: {
                    Label("Snapshots", systemImage: "archivebox")
                }
                .help("Snapshots of the tables and tables no agent declares any more")
                .disabled(!model.core.state.isRunning || !store.loaded)
            }
            ToolbarItem {
                Button("Reload", systemImage: "arrow.clockwise") { Task { await reload() } }
                    .disabled(!model.core.state.isRunning)
            }
        }
        .sheet(isPresented: $showingBackups) { TableBackupsSheet() }
        .sheet(isPresented: $showingRetired, onDismiss: { Task { await store.load() } }) { RetiredTablesSheet() }
        .alert(snapshot?.title ?? "", isPresented: Binding(get: { snapshot != nil }, set: { if !$0 { snapshot = nil } }), presenting: snapshot) { _ in
            Button("OK", role: .cancel) {}
        } message: { s in
            Text(s.message)
        }
        .task(id: ReloadKey(running: model.core.state.isRunning, base: store.client.base)) {
            // New proposals come and row counts move: read the list again while the page is shown
            // (never the rows: that would lose the page and the selection).
            while model.core.state.isRunning && !Task.isCancelled {
                await store.load()
                pickFirst()
                try? await Task.sleep(for: .seconds(10))
            }
        }
    }

    private struct ReloadKey: Equatable {
        let running: Bool
        let base: URL
    }

    @ViewBuilder private var detail: some View {
        switch selection {
        case .table(let ref)?:
            if let t = store.table(ref) {
                TableDetail(table: t).id(ref)
            } else {
                ContentUnavailableView("Table gone", systemImage: "tablecells", description: Text("\(ref) is no longer shared with people."))
            }
        case .proposal(let id)?:
            if let p = store.proposals.first(where: { $0.id == id }) {
                ProposalDetail(proposal: p) { decided in
                    selection = store.table(decided.ref) != nil ? .table(decided.ref) : nil
                    pickFirst()
                }
                .id(id)
            } else if let why = store.decisionProblems[id] {
                // A refused Accept marks it failed, so it is no longer open: say why it didn't apply.
                ContentUnavailableView("Proposal \(id) wasn't applied", systemImage: "xmark.octagon", description: Text(why))
            } else {
                ContentUnavailableView("Proposal decided", systemImage: "checkmark.circle", description: Text("It is no longer open."))
            }
        case nil:
            ContentUnavailableView("No table selected", systemImage: "tablecells", description: Text("Pick a table to read its rows."))
        }
    }

    /// Keeps a selection that still exists; else the first table, else the first proposal.
    private func pickFirst() {
        switch selection {
        case .table(let ref)? where store.table(ref) != nil: return
        case .proposal(let id)? where store.proposals.contains(where: { $0.id == id }) || store.decisionProblems[id] != nil: return
        default: break
        }
        if let owner = store.owners.first, let t = store.tables(of: owner).first {
            selection = .table(t.table)
        } else {
            selection = store.proposals.first.map { .proposal($0.id) }
        }
    }

    private func reload() async {
        await store.load()
        pickFirst()
        await store.reloadRows()
    }

    private func takeSnapshot() async {
        switch await store.snapshot() {
        case .success(let b): snapshot = SnapshotOutcome(title: "Snapshot taken", message: b.path)
        case .failure(let e): snapshot = SnapshotOutcome(title: "No snapshot", message: e.message)
        }
    }
}

enum TablesSelection: Hashable {
    case table(String)
    case proposal(Int64)
}

// MARK: The list

/// Open proposals first, then the tables grouped by the agent that owns them.
private struct TablesSidebar: View {
    @Environment(AppModel.self) private var model
    @Binding var selection: TablesSelection?

    var body: some View {
        let store = model.tables
        List(selection: $selection) {
            if !store.proposals.isEmpty {
                Section("Proposals") {
                    ForEach(store.proposals) { p in
                        ProposalRow(proposal: p).tag(TablesSelection.proposal(p.id))
                    }
                }
            }
            ForEach(store.owners, id: \.self) { owner in
                Section(model.fleet.agent(owner)?.name ?? owner) {
                    ForEach(store.tables(of: owner)) { t in
                        TableInfoRow(table: t).tag(TablesSelection.table(t.table))
                    }
                }
            }
        }
        .listStyle(.sidebar)
    }
}

private let untrustedTableHelp = "Its rows hold input from outside the swarm (a client's messages, a web page): an agent that reads them has its run marked."

private struct TableInfoRow: View {
    let table: TableInfo

    var body: some View {
        HStack(alignment: .top, spacing: 6) {
            VStack(alignment: .leading, spacing: 2) {
                Text(table.name).fontWeight(.medium).lineLimit(1)
                Text(detail).font(.caption).foregroundStyle(.secondary).lineLimit(1)
                Text(access).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                if let e = table.error {
                    Text(e).font(.caption).foregroundStyle(.red).lineLimit(3)
                }
            }
            Spacer(minLength: 0)
            if let e = table.error {
                Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                    .help("Its latest definition isn't applied (it keeps the one before): \(e)")
            }
            if table.untrusted {
                Image(systemName: "shield.lefthalf.filled").foregroundStyle(.orange).help(untrustedTableHelp)
            }
        }
        .padding(.vertical, 2)
    }

    private var detail: String {
        var parts = [rowCount(table.rows)]
        if let d = table.updatedDate { parts.append("updated " + d.formatted(.relative(presentation: .named))) }
        return parts.joined(separator: " · ")
    }

    private var access: String { table.access.summary + (table.canWrite ? "" : " · read only") }
}

private struct ProposalRow: View {
    let proposal: TableProposal

    var body: some View {
        HStack(alignment: .top, spacing: 6) {
            Image(systemName: proposal.remove ? "minus.circle" : "square.and.pencil").foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: 3) {
                Text(proposal.ref).fontWeight(.medium).lineLimit(1)
                Text(proposal.reason).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                if proposal.widens { TableBadge(text: "Widens access", color: .orange) }
            }
        }
        .padding(.vertical, 2)
    }
}

private struct TableBadge: View {
    let text: String
    let color: Color

    var body: some View {
        Text(text).font(.caption2).foregroundStyle(color)
            .padding(.horizontal, 6).padding(.vertical, 1)
            .background(Capsule().fill(color.opacity(0.18)))
    }
}

private func rowCount(_ n: some BinaryInteger) -> String { "\(n) \(n == 1 ? "row" : "rows")" }

// MARK: A table's rows

/// A header's sort. The core sorts (`order`), so comparing here is left to it.
nonisolated private struct ColumnSort: SortComparator, Hashable {
    let column: String
    var order: SortOrder = .forward

    func compare(_ lhs: TableRecord, _ rhs: TableRecord) -> ComparisonResult { .orderedSame }
}

private struct TableDetail: View {
    @Environment(AppModel.self) private var model
    let table: TableInfo
    @State private var sort: [ColumnSort] = []
    @State private var rowSelection: Set<Int64> = []
    @State private var filterColumn = ""
    @State private var filterText = ""
    @AppStorage("tables.showSystemColumns") private var showSystem = false
    @State private var sheet: RowSheet?
    @State private var deleting: [Int64] = []
    @State private var confirmingDelete = false
    @State private var actionProblem: String?

    struct RowSheet: Identifiable {
        let id = UUID()
        let row: TableRecord?
        let readOnly: Bool
    }

    private var store: TablesStore { model.tables }
    private var shown: Bool { store.shown == table.table }
    private var rows: [TableRecord] { shown ? store.rows : [] }

    /// The declared columns, with the core's own around them when asked for.
    private var columns: [TableColumnInfo] {
        let sys = TableColumnInfo.system
        return showSystem ? [sys[0]] + table.columns + sys.dropFirst() : table.columns
    }

    private var filterColumns: [TableColumnInfo] { table.columns + TableColumnInfo.system }
    private var filterInfo: TableColumnInfo? { filterColumns.first { $0.name == filterColumn } }
    private var order: [String] { TableRowsQuery.order(sort.map { ($0.column, $0.order == .reverse) }) }

    var body: some View {
        VStack(spacing: 0) {
            header
            Divider()
            filterBar
            Divider()
            if rows.isEmpty {
                if store.loadingRows || !shown {
                    ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
                } else if let p = store.rowsProblem {
                    ContentUnavailableView("Can't read the rows", systemImage: "exclamationmark.triangle", description: Text(p))
                } else if !store.filter.isEmpty {
                    ContentUnavailableView("No matching rows", systemImage: "line.3.horizontal.decrease.circle", description: Text("No row matches the filter."))
                } else {
                    ContentUnavailableView("No rows yet", systemImage: "tablecells",
                                           description: Text(table.canWrite ? "Its agent adds rows as it works, or add one here." : "Its agent adds rows as it works."))
                }
            } else {
                rowsTable
            }
            Divider()
            footer
        }
        .sheet(item: $sheet) { s in TableRowSheet(table: table, row: s.row, readOnly: s.readOnly) }
        .confirmationDialog(deleting.count == 1 ? "Delete this row?" : "Delete \(deleting.count) rows?", isPresented: $confirmingDelete) {
            Button("Delete", role: .destructive) { Task { await delete() } }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("They're removed from \(table.table) for good; only restoring a snapshot (Backups…) brings them back.")
        }
        .onChange(of: sort) { Task { await store.show(table.table, order: order, filter: store.filter) } }
        .onAppear {
            if filterColumn.isEmpty {
                filterColumn = table.columns.first { $0.kind == .text }?.name ?? table.columns.first?.name ?? "_id"
            }
        }
        .task(id: table.table) { await store.show(table.table) }
    }

    // MARK: Header

    private var header: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Text(table.table).font(.title3).fontWeight(.semibold).textSelection(.enabled)
                if table.untrusted { TableBadge(text: "Outside input", color: .orange).help(untrustedTableHelp) }
                if !table.canWrite { TableBadge(text: "Read only", color: .secondary).help("Its access lets people read it, not write it.") }
                Spacer()
                if table.canWrite {
                    Button("Add Row…", systemImage: "plus") { sheet = RowSheet(row: nil, readOnly: false) }
                    Button("Edit…", systemImage: "pencil") { open(rowSelection) }
                        .disabled(rowSelection.count != 1)
                    Button("Delete…", systemImage: "trash") { askDelete(rowSelection) }
                        .disabled(rowSelection.isEmpty || store.busy.contains("delete"))
                }
            }
            .controlSize(.small)
            if let d = table.description, !d.isEmpty {
                Text(d).font(.callout).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            Text(facts).font(.caption).foregroundStyle(.secondary)
            if let e = table.error {
                Label("Its latest definition isn't applied, so it keeps the one before: \(e)", systemImage: "exclamationmark.triangle.fill")
                    .font(.callout).foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
            }
            if table.untrusted {
                Label(untrustedTableHelp, systemImage: "shield.lefthalf.filled")
                    .font(.callout).foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
            } else if shown, let why = store.untrusted {
                Label("Some rows were written from input outside the swarm (\(why)); they carry a shield.", systemImage: "shield.lefthalf.filled")
                    .font(.callout).foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
            }
            if shown, let note = store.note { Text(note).font(.caption).foregroundStyle(.secondary) }
            if let p = actionProblem ?? (shown && !rows.isEmpty ? store.rowsProblem : nil) {
                Label(p, systemImage: "xmark.octagon.fill").foregroundStyle(.red).textSelection(.enabled)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var facts: String {
        var parts: [String] = []
        if !table.keyColumns.isEmpty { parts.append("Key: " + table.keyColumns.joined(separator: ", ")) }
        parts.append("\(table.columns.count) \(table.columns.count == 1 ? "column" : "columns")")
        parts.append("Access: " + table.access.summary)
        return parts.joined(separator: " · ")
    }

    // MARK: Filter

    private var filterBar: some View {
        HStack(spacing: 8) {
            Picker("Filter by", selection: $filterColumn) {
                Section("Columns") {
                    ForEach(table.columns) { Text($0.name).tag($0.name) }
                }
                Section("Row") {
                    ForEach(TableColumnInfo.system) { Text($0.title).tag($0.name) }
                }
            }
            .labelsHidden()
            .fixedSize()
            TextField("Filter", text: $filterText, prompt: Text(filterInfo?.kind == .text ? "Contains…" : "Equals…"))
                .textFieldStyle(.roundedBorder)
                .frame(minWidth: 140, maxWidth: 260)
                .onSubmit(applyFilter)
            Button("Filter", action: applyFilter)
                .disabled(filterInfo == nil)
            if !store.filter.isEmpty && shown {
                Button("Clear") {
                    filterText = ""
                    applyFilter()
                }
            }
            Spacer()
            Toggle("Show system columns", isOn: $showSystem)
                .toggleStyle(.checkbox)
                .help("The core's own columns: the row's id, when it was added and last changed, and who wrote it last.")
        }
        .controlSize(.small)
        .padding(.horizontal, 12).padding(.vertical, 6)
    }

    private func applyFilter() {
        guard let c = filterInfo else { return }
        rowSelection = []
        Task { await store.show(table.table, order: order, filter: TableFilter.filter(c, text: filterText)) }
    }

    // MARK: Rows

    private var rowsTable: some View {
        Table(of: TableRecord.self, selection: $rowSelection, sortOrder: $sort) {
            TableColumn("") { (row: TableRecord) in
                if let why = row.untrusted {
                    Image(systemName: "shield.lefthalf.filled").foregroundStyle(.orange)
                        .help("Written from input outside the swarm: \(why)")
                }
            }
            .width(16)
            TableColumnForEach(columns) { c in
                TableColumn(Text(verbatim: c.title), sortUsing: ColumnSort(column: c.name)) { (row: TableRecord) in
                    TableCell(value: row[c.name], column: c)
                }
                .width(min: 40, ideal: idealWidth(c))
            }
        } rows: {
            ForEach(rows) { r in TableRow(r) }
        }
        .contextMenu(forSelectionType: Int64.self) { ids in
            if ids.count == 1 { Button(table.canWrite ? "Edit…" : "Open…") { open(ids) } }
            if table.canWrite && !ids.isEmpty {
                Button(ids.count == 1 ? "Delete…" : "Delete \(ids.count) Rows…", role: .destructive) { askDelete(ids) }
            }
        } primaryAction: { ids in
            open(ids)
        }
    }

    private func idealWidth(_ c: TableColumnInfo) -> CGFloat {
        switch c.kind {
        case .bool: 60
        case .integer, .number: 90
        case .time: 150
        case .json: 220
        case .text: c.name == "_by" ? 90 : 180
        }
    }

    private var footer: some View {
        HStack(spacing: 8) {
            Text(countText).font(.caption).foregroundStyle(.secondary).monospacedDigit()
            if !rowSelection.isEmpty {
                Text("· \(rowSelection.count) selected").font(.caption).foregroundStyle(.secondary).monospacedDigit()
            }
            Spacer()
            if store.loadingRows && !rows.isEmpty { ProgressView().controlSize(.small) }
            if shown && store.more {
                Button("Load More") { Task { await store.loadMore() } }
                    .controlSize(.small)
                    .disabled(store.loadingRows)
            }
        }
        .padding(.horizontal, 12).padding(.vertical, 6)
    }

    private var countText: String {
        let filtered = shown && !store.filter.isEmpty
        let total: Int64? = filtered ? store.matching : table.rows
        if shown && store.more, let total { return "Showing \(rows.count) of \(rowCount(total))" + (filtered ? " matching" : "") }
        return rowCount(rows.count) + (filtered ? " matching" : "")
    }

    // MARK: Actions

    private func open(_ ids: Set<Int64>) {
        guard ids.count == 1, let id = ids.first, let r = rows.first(where: { $0.id == id }) else { return }
        sheet = RowSheet(row: r, readOnly: !table.canWrite)
    }

    private func askDelete(_ ids: Set<Int64>) {
        guard table.canWrite, !ids.isEmpty else { return }
        deleting = ids.sorted()
        confirmingDelete = true
    }

    private func delete() async {
        actionProblem = await store.delete(ids: deleting, in: table.table)
        if actionProblem == nil { rowSelection.subtract(deleting) }
        deleting = []
    }
}

/// One cell, read by its column's type; "—" for no value.
private struct TableCell: View {
    let value: JSONValue?
    let column: TableColumnInfo

    var body: some View {
        if let text = TableValue.text(value, type: column.kind) {
            switch column.kind {
            case .time:
                if let d = TableValue.date(from: text) {
                    Text(d.formatted(date: .abbreviated, time: .shortened)).help(text)
                } else {
                    Text(text)
                }
            case .integer, .number:
                Text(text).monospacedDigit().frame(maxWidth: .infinity, alignment: .trailing)
            case .json:
                Text(text).font(.body.monospaced()).lineLimit(1).help(text)
            case .bool:
                Text(text)
            case .text:
                Text(text).lineLimit(1).help(text.count > 40 ? text : "")
            }
        } else {
            Text("—").foregroundStyle(.tertiary)
        }
    }
}

// MARK: Adding and editing a row

/// A form with a field per column. A new row sends the columns with a value; an edit `_id` and
/// only the columns changed (a cleared one as null). Read-only tables open it to read a row whole.
private struct TableRowSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let table: TableInfo
    let row: TableRecord?
    let readOnly: Bool
    @State private var drafts: [String: TableFieldDraft] = [:]
    @State private var initial: [String: TableFieldDraft] = [:]
    @State private var failure: String?
    @State private var busy = false

    private var isNew: Bool { row == nil }

    private var toSend: [String: JSONValue]? {
        TableFieldDraft.row(columns: table.columns, drafts: drafts, initial: isNew ? nil : initial, id: row?.id)
    }

    private var title: String {
        guard let row else { return "Add a Row to \(table.table)" }
        return readOnly ? "Row \(row.id) of \(table.table)" : "Edit Row \(row.id) of \(table.table)"
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(title).font(.title3).fontWeight(.semibold).lineLimit(2)
            Form {
                Section {
                    ForEach(table.columns) { c in
                        TableFieldEditor(column: c, draft: binding(c), readOnly: readOnly, original: row?[c.name])
                    }
                } footer: {
                    if isNew && !table.keyColumns.isEmpty {
                        Text("A row with the same \(table.keyColumns.joined(separator: ", ")) as one already there updates that row instead of adding one.")
                            .font(.caption).foregroundStyle(.secondary)
                    }
                }
                if let row {
                    Section("Row") {
                        LabeledContent("ID", value: String(row.id))
                        if let d = row.created { LabeledContent("Added", value: d.formatted(date: .abbreviated, time: .standard)) }
                        if let d = row.at { LabeledContent("Last changed", value: d.formatted(date: .abbreviated, time: .standard)) }
                        if let by = row.by, !by.isEmpty { LabeledContent("Last written by", value: by) }
                        if let why = row.untrusted {
                            Label("Written from input outside the swarm: \(why)", systemImage: "shield.lefthalf.filled").foregroundStyle(.orange)
                        }
                    }
                }
            }
            .formStyle(.grouped)
            .frame(minHeight: 260, idealHeight: 440)
            if let failure {
                Label(failure, systemImage: "xmark.octagon.fill").foregroundStyle(.red).textSelection(.enabled)
            }
            HStack {
                if busy { ProgressView().controlSize(.small) }
                Spacer()
                if readOnly {
                    Button("Done") { dismiss() }.keyboardShortcut(.defaultAction)
                } else {
                    Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                    Button(isNew ? "Add" : "Save") { Task { await save() } }
                        .keyboardShortcut(.defaultAction)
                        .disabled(busy || toSend == nil || (isNew ? toSend?.isEmpty == true : drafts == initial))
                        .help(isNew && toSend?.isEmpty == true ? "Give at least one column a value." : "")
                }
            }
        }
        .padding(20)
        .frame(width: 580)
        .onAppear(perform: prepare)
    }

    private func binding(_ c: TableColumnInfo) -> Binding<TableFieldDraft> {
        Binding(get: { drafts[c.name] ?? TableFieldDraft() }, set: { drafts[c.name] = $0 })
    }

    private func prepare() {
        guard drafts.isEmpty else { return }
        for c in table.columns {
            initial[c.name] = row.map { TableFieldDraft(c, value: $0[c.name]) } ?? TableFieldDraft.new(c)
        }
        drafts = initial
    }

    private func save() async {
        guard let body = toSend else { return }
        busy = true
        defer { busy = false }
        failure = await model.tables.put([body], in: table.table)
        if failure == nil { dismiss() }
    }
}

/// One column's field: text and numbers typed, yes/no a toggle, a time a date picker, JSON an
/// editor checked as JSON. An optional yes/no or time can be cleared back to no value.
private struct TableFieldEditor: View {
    let column: TableColumnInfo
    @Binding var draft: TableFieldDraft
    let readOnly: Bool
    let original: JSONValue?

    var body: some View {
        if readOnly {
            LabeledContent { readOnlyValue } label: { label }
        } else {
            VStack(alignment: .leading, spacing: 4) {
                editor
                if case .failure(let p) = draft.value(for: column) {
                    Text(p.message).font(.caption).foregroundStyle(.red)
                }
            }
        }
    }

    @ViewBuilder private var label: some View {
        Text(column.name)
        Text(caption)
    }

    private var caption: String {
        var parts = [column.type]
        if column.required { parts.append("required") }
        if let d = column.description, !d.isEmpty { parts.append(d) }
        return parts.joined(separator: " · ")
    }

    private var prompt: Text { Text(column.required ? "Required" : "No value") }

    @ViewBuilder private var editor: some View {
        switch column.kind {
        case .text:
            TextField(text: $draft.text, prompt: prompt, axis: .vertical) { label }
                .lineLimit(1...6)
        case .integer, .number:
            TextField(text: $draft.text, prompt: prompt) { label }
                .monospacedDigit()
        case .bool:
            LabeledContent {
                optional(isSet: draft.flag != nil, set: { draft.flag = false }, clear: { draft.flag = nil }) {
                    Toggle(column.name, isOn: Binding(get: { draft.flag ?? false }, set: { draft.flag = $0 }))
                        .labelsHidden()
                }
            } label: { label }
        case .time:
            LabeledContent {
                optional(isSet: draft.date != nil, set: { draft.date = Date() }, clear: { draft.date = nil }) {
                    DatePicker(column.name, selection: Binding(get: { draft.date ?? Date() }, set: { draft.date = $0 }),
                               displayedComponents: [.date, .hourAndMinute])
                        .labelsHidden()
                }
            } label: { label }
        case .json:
            VStack(alignment: .leading, spacing: 4) {
                label
                TextEditor(text: $draft.text)
                    .font(.body.monospaced())
                    .frame(minHeight: 70, maxHeight: 160)
                    .scrollContentBackground(.hidden)
                    .padding(4)
                    .background(RoundedRectangle(cornerRadius: 6).fill(.background))
                    .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(.separator))
            }
        }
    }

    /// The control when the field has a value (with a way back to none for an optional column),
    /// else "No value" and a way to give one.
    @ViewBuilder
    private func optional<C: View>(isSet: Bool, set: @escaping () -> Void, clear: @escaping () -> Void, @ViewBuilder control: () -> C) -> some View {
        HStack(spacing: 6) {
            if isSet {
                control()
                if !column.required {
                    Button("Clear", systemImage: "xmark.circle.fill", action: clear)
                        .labelStyle(.iconOnly)
                        .buttonStyle(.borderless)
                        .foregroundStyle(.secondary)
                        .help("No value")
                }
            } else {
                Text("No value").foregroundStyle(.secondary)
                Button("Set", action: set)
            }
        }
    }

    @ViewBuilder private var readOnlyValue: some View {
        if let v = original, v != .null {
            switch column.kind {
            case .json:
                Text(TableValue.pretty(v)).font(.caption.monospaced()).textSelection(.enabled).multilineTextAlignment(.leading)
            case .time:
                let s = v.string ?? ""
                Text(TableValue.date(from: s)?.formatted(date: .abbreviated, time: .standard) ?? s).textSelection(.enabled).help(s)
            default:
                Text(TableValue.text(v, type: column.kind) ?? "").textSelection(.enabled)
            }
        } else {
            Text("—").foregroundStyle(.tertiary)
        }
    }
}

// MARK: A proposal

/// An agent's proposal: why, what changes, the definition it would take, and Accept or Reject
/// with an optional note the agent is told.
private struct ProposalDetail: View {
    @Environment(AppModel.self) private var model
    let proposal: TableProposal
    let decided: (TableProposal) -> Void
    @State private var note = ""
    @State private var failure: String?

    private var busy: Bool { model.tables.busy.contains("proposal-\(proposal.id)") }
    /// The table as people reach it now (nil: new, or not shared with people).
    private var current: TableInfo? { model.tables.table(proposal.ref) }

    var body: some View {
        Form {
            Section {
                LabeledContent("Agent", value: model.fleet.agent(proposal.owner)?.name ?? proposal.owner)
                LabeledContent("Table", value: proposal.ref)
                if let d = proposal.createdDate {
                    LabeledContent("Proposed", value: d.formatted(date: .abbreviated, time: .shortened))
                }
                if proposal.widens {
                    Label("Widens access: more agents or people would reach this table than now.", systemImage: "exclamationmark.triangle.fill")
                        .foregroundStyle(.orange)
                }
                if let u = proposal.untrusted {
                    Label("Proposed from a run that held input from outside the swarm: \(u)", systemImage: "shield.lefthalf.filled")
                        .foregroundStyle(.orange)
                }
                if proposal.remove {
                    Label("Removes the table. Its rows are kept as a retired table until dropped (Retired Tables…).", systemImage: "minus.circle")
                }
            } header: {
                HStack(spacing: 8) {
                    Text("Proposal \(proposal.id)")
                    if proposal.widens { TableBadge(text: "Widens access", color: .orange) }
                }
            }
            Section("Why") {
                Text(proposal.reason.isEmpty ? "No reason given." : proposal.reason).textSelection(.enabled)
            }
            if !proposal.changes.isEmpty {
                Section("Changes") {
                    ForEach(Array(proposal.changes.enumerated()), id: \.offset) { _, c in
                        HStack(alignment: .firstTextBaseline, spacing: 6) {
                            Text("•").foregroundStyle(.secondary)
                            Text(c).textSelection(.enabled)
                        }
                    }
                }
            }
            if let d = proposal.definition, !proposal.remove { definition(d) }
            Section {
                TextField("Note", text: $note, prompt: Text("Optional: the agent is told"), axis: .vertical)
                    .lineLimit(1...4)
                if let failure {
                    Label(failure, systemImage: "xmark.octagon.fill").foregroundStyle(.red).textSelection(.enabled)
                }
                HStack {
                    if busy { ProgressView().controlSize(.small) }
                    Spacer()
                    Button("Reject") { Task { await decide(false) } }
                        .disabled(busy)
                    Button("Accept") { Task { await decide(true) } }
                        .buttonStyle(.borderedProminent)
                        .disabled(busy)
                }
            } header: {
                SectionTitle("Decide", note: proposal.remove
                    ? "Accepting takes the table out of \(proposal.owner)'s agent.yaml; its rows stay as a retired table. Either way the agent is told, with your note."
                    : "Accepting writes the definition into \(proposal.owner)'s agent.yaml; the core then creates or migrates the table. Either way the agent is told, with your note.")
            }
        }
        .formStyle(.grouped)
    }

    private func definition(_ d: TableDefinition) -> some View {
        Section("Proposed definition") {
            if let desc = d.description, !desc.isEmpty { Text(desc).foregroundStyle(.secondary) }
            ForEach(d.columns) { c in
                LabeledContent {
                    Text(c.type + (c.required ? ", required" : "")).foregroundStyle(.secondary)
                } label: {
                    Text(c.name).monospaced()
                    if let detail = columnDetail(c) { Text(detail) }
                }
            }
            if let k = d.key, !k.isEmpty { LabeledContent("Key", value: k.joined(separator: ", ")) }
            if let ix = d.indexes, !ix.isEmpty {
                LabeledContent("Indexes", value: ix.map { $0.joined(separator: " + ") }.joined(separator: ", "))
            }
            LabeledContent("Access") {
                VStack(alignment: .trailing, spacing: 2) {
                    Text(d.access.summary)
                    if let now = current?.access, now != d.access {
                        Text("now \(now.summary)").font(.caption).foregroundStyle(.secondary)
                    }
                }
            }
            if d.untrusted == true { LabeledContent("Rows hold outside input", value: "Yes") }
            if let was = d.was, !was.isEmpty { LabeledContent("Renamed from", value: was) }
        }
    }

    private func columnDetail(_ c: TableColumnInfo) -> String? {
        var parts: [String] = []
        if let was = c.was, !was.isEmpty { parts.append("was \(was)") }
        if let d = c.description, !d.isEmpty { parts.append(d) }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    private func decide(_ accept: Bool) async {
        failure = nil
        switch await model.tables.decide(proposal.id, accept: accept, note: note) {
        case .success(let p): decided(p)
        case .failure(let e): failure = e.message
        }
    }
}

// MARK: Snapshots and retired tables

private struct TableBackupsSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var failure: String?
    @State private var loading = true

    private var backups: [TableBackup] { (model.tables.backups?.backups ?? []).sorted { $0.at > $1.at } }

    var body: some View {
        let store = model.tables
        VStack(alignment: .leading, spacing: 12) {
            Text("Table Snapshots").font(.title3).fontWeight(.semibold)
            Text("The core keeps copies of tables.db: hourly ones, one before each migration, rename, drop or restore, and the ones taken here. Restoring needs the core stopped:")
                .font(.callout).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            Text("stormo core down && stormo tables restore <file> && stormo core up")
                .font(.callout.monospaced()).textSelection(.enabled)
            Text("Add --only <agent>.<table> to restore just one table; the file it replaces is kept.")
                .font(.caption).foregroundStyle(.secondary)
            Group {
                if !backups.isEmpty {
                    Table(backups) {
                        TableColumn("File") { b in Text(b.file).font(.callout.monospaced()).textSelection(.enabled).lineLimit(1).truncationMode(.middle) }
                            .width(min: 200, ideal: 300)
                        TableColumn("Kind", value: \.kind).width(min: 60, ideal: 90)
                        TableColumn("Taken") { b in Text(b.date?.formatted(date: .abbreviated, time: .shortened) ?? b.at) }
                            .width(min: 100, ideal: 140)
                        TableColumn("Size") { b in
                            Text(ByteCountFormatter.string(fromByteCount: b.bytes, countStyle: .file)).monospacedDigit()
                                .frame(maxWidth: .infinity, alignment: .trailing)
                        }
                        .width(min: 60, ideal: 70)
                    }
                } else if loading {
                    ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
                } else if failure == nil {
                    ContentUnavailableView("No snapshots yet", systemImage: "archivebox")
                }
            }
            .frame(minHeight: 240)
            if let dir = store.backups?.dir, !dir.isEmpty {
                Text(dir).font(.caption.monospaced()).foregroundStyle(.secondary).textSelection(.enabled).lineLimit(2)
            }
            if let failure {
                Label(failure, systemImage: "xmark.octagon.fill").foregroundStyle(.red).textSelection(.enabled)
            }
            HStack {
                Button("Snapshot Now") { Task { await snap() } }
                    .disabled(store.busy.contains("snapshot"))
                if store.busy.contains("snapshot") { ProgressView().controlSize(.small) }
                Spacer()
                Button("Done") { dismiss() }.keyboardShortcut(.defaultAction)
            }
        }
        .padding(20)
        .frame(width: 680)
        .task {
            failure = await store.loadBackups()
            loading = false
        }
    }

    private func snap() async {
        switch await model.tables.snapshot() {
        case .success: failure = await model.tables.loadBackups()
        case .failure(let e): failure = e.message
        }
    }
}

private struct RetiredTablesSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var failure: String?
    @State private var loading = true
    @State private var dropping: TableInfo?

    var body: some View {
        let store = model.tables
        VStack(alignment: .leading, spacing: 12) {
            Text("Retired Tables").font(.title3).fontWeight(.semibold)
            Text("Tables gone from their agent's agent.yaml. Their rows are kept until you drop them.")
                .font(.callout).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            Group {
                if !store.retired.isEmpty {
                    List(store.retired) { t in
                        HStack {
                            VStack(alignment: .leading, spacing: 2) {
                                Text(t.table).fontWeight(.medium)
                                Text(retiredDetail(t)).font(.caption).foregroundStyle(.secondary)
                            }
                            Spacer()
                            if store.busy.contains("drop-\(t.table)") { ProgressView().controlSize(.small) }
                            Button("Drop…", role: .destructive) { dropping = t }
                                .disabled(store.busy.contains("drop-\(t.table)"))
                        }
                        .padding(.vertical, 2)
                    }
                } else if loading {
                    ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
                } else if failure == nil {
                    ContentUnavailableView("No retired tables", systemImage: "tablecells")
                }
            }
            .frame(minHeight: 200)
            if let failure {
                Label(failure, systemImage: "xmark.octagon.fill").foregroundStyle(.red).textSelection(.enabled)
            }
            HStack {
                Spacer()
                Button("Done") { dismiss() }.keyboardShortcut(.defaultAction)
            }
        }
        .padding(20)
        .frame(width: 520)
        .confirmationDialog("Drop \(dropping?.table ?? "this table")?", isPresented: Binding(get: { dropping != nil }, set: { if !$0 { dropping = nil } }),
                            presenting: dropping) { t in
            Button("Drop \(t.table)", role: .destructive) { Task { failure = await store.drop(t.table) } }
            Button("Cancel", role: .cancel) {}
        } message: { t in
            Text("Its \(rowCount(t.rows)) are removed for good. The core takes a snapshot first, so only restoring that snapshot (Backups…) brings them back.")
        }
        .task {
            failure = await store.loadRetired()
            loading = false
        }
    }

    private func retiredDetail(_ t: TableInfo) -> String {
        var parts = [rowCount(t.rows)]
        if let d = t.updatedDate { parts.append("retired " + d.formatted(date: .abbreviated, time: .shortened)) }
        return parts.joined(separator: " · ")
    }
}
