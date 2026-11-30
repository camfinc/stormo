import Foundation
import Observation

/// The Tables page: the agents' shared tables a person reaches, a page of one table's rows at a
/// time (sorted and filtered by the core), writes where the table lets people write, the open
/// proposals to decide, snapshots and retired tables. Held in memory only: rows can name clients.
@MainActor @Observable
public final class TablesStore {
    public private(set) var tables: [TableInfo] = []
    public private(set) var proposals: [TableProposal] = []
    /// The list has been read from this core at least once.
    public private(set) var loaded = false
    /// The core answered 404: it predates tables.
    public private(set) var unsupported = false
    /// Why the list cannot be read now.
    public private(set) var problem: String?

    /// The table whose rows are shown, and how: `order` (`-col` descending) and `filter` (a where).
    public private(set) var shown: String?
    public private(set) var order: [String] = []
    public private(set) var filter: [String: JSONValue] = [:]
    public private(set) var rows: [TableRecord] = []
    public private(set) var more = false
    public private(set) var untrusted: String?
    public private(set) var note: String?
    /// How many rows the filter matches (nil without a filter, or until counted).
    public private(set) var matching: Int64?
    public private(set) var loadingRows = false
    /// Why the rows cannot be read, or why the last write failed, in the core's words.
    public var rowsProblem: String?
    /// Calls on their way: "put", "delete", "snapshot", "proposal-<id>", "drop-<table>".
    public private(set) var busy: Set<String> = []

    /// Why deciding a proposal failed, by its id, in the core's words. A refused Accept marks the
    /// proposal failed, so it leaves the open list: the page keeps saying why.
    public private(set) var decisionProblems: [Int64: String] = [:]

    public private(set) var backups: TableBackupList?
    public private(set) var retired: [TableInfo] = []

    /// Rows per page.
    public static let pageSize = 100

    @ObservationIgnored private var nextOffset: Int?
    /// Bumped by every new read of rows, so a late answer for an older one is dropped.
    @ObservationIgnored private var generation = 0

    public var client: CoreClient {
        didSet { if client.base != oldValue.base || client.token != oldValue.token { clear() } }
    }

    public init(client: CoreClient) { self.client = client }

    /// The tables, grouped by the agent that owns them (agents by id, tables by name).
    public var owners: [String] { Array(Set(tables.map(\.owner))).sorted() }

    public func tables(of owner: String) -> [TableInfo] {
        tables.filter { $0.owner == owner }.sorted { $0.name < $1.name }
    }

    public func table(_ ref: String) -> TableInfo? { tables.first { $0.table == ref } }

    public func load() async {
        do {
            let list = try await client.tables()
            tables = list.tables
            proposals = list.proposals.filter(\.isOpen)
            loaded = true
            unsupported = false
            problem = nil
        } catch CoreClient.Failure.notFound {
            unsupported = true
            problem = nil
        } catch {
            problem = Self.describe(error)
        }
    }

    // MARK: Rows

    /// Shows the first page of a table's rows, sorted and filtered so (nil: none shown).
    public func show(_ table: String?, order: [String] = [], filter: [String: JSONValue] = [:]) async {
        generation += 1
        let g = generation
        shown = table
        self.order = order
        self.filter = filter
        rows = []
        more = false
        nextOffset = nil
        untrusted = nil
        note = nil
        matching = nil
        rowsProblem = nil
        guard let table else { return }
        await read(table, offset: 0, generation: g)
        if !filter.isEmpty, g == generation, let c = try? await client.tableCount(table: table, filter: filter), g == generation {
            matching = c.count
        }
    }

    /// The first page again, sorted and filtered as now.
    public func reloadRows() async {
        await show(shown, order: order, filter: filter)
    }

    /// The next page, after the rows shown.
    public func loadMore() async {
        guard let table = shown, more, let offset = nextOffset, !loadingRows else { return }
        await read(table, offset: offset, generation: generation)
    }

    private func read(_ table: String, offset: Int, generation g: Int) async {
        loadingRows = true
        defer { if g == generation { loadingRows = false } }
        do {
            let page = try await client.tableRows(TableRowsQuery(table: table, filter: filter, order: order, limit: Self.pageSize, offset: offset))
            guard g == generation else { return }
            let have = Set(rows.map(\.id))
            rows += page.rows.filter { !have.contains($0.id) }
            more = page.more
            nextOffset = page.nextOffset
            untrusted = untrusted ?? page.untrusted
            note = page.note
            rowsProblem = nil
        } catch {
            guard g == generation else { return }
            rowsProblem = Self.describe(error)
        }
    }

    // MARK: Writing

    /// Adds or updates rows of a table (see `CoreClient.putTableRows`), then reads it again.
    /// Returns the problem in the core's words, nil when done.
    public func put(_ rows: [[String: JSONValue]], in table: String) async -> String? {
        busy.insert("put")
        defer { busy.remove("put") }
        do {
            _ = try await client.putTableRows(rows, table: table)
        } catch {
            return Self.describe(error)
        }
        await afterWrite(table)
        return nil
    }

    /// Deletes rows of a table by id, then reads it again. Returns the problem, nil when done.
    public func delete(ids: [Int64], in table: String) async -> String? {
        busy.insert("delete")
        defer { busy.remove("delete") }
        do {
            _ = try await client.deleteTableRows(ids: ids, table: table)
        } catch {
            return Self.describe(error)
        }
        await afterWrite(table)
        return nil
    }

    private func afterWrite(_ table: String) async {
        await load()
        if shown == table { await reloadRows() }
    }

    // MARK: Proposals

    /// Accepts or rejects an open proposal, then reads the list again.
    public func decide(_ id: Int64, accept: Bool, note: String) async -> Result<TableProposal, TablesProblem> {
        busy.insert("proposal-\(id)")
        defer { busy.remove("proposal-\(id)") }
        let result: Result<TableProposal, TablesProblem>
        do {
            result = .success(try await client.decideTableProposal(id, accept: accept, note: note.trimmingCharacters(in: .whitespacesAndNewlines)))
            decisionProblems[id] = nil
        } catch {
            let message = Self.describe(error)
            decisionProblems[id] = message
            result = .failure(TablesProblem(message))
        }
        await load()
        // An accepted change can add, rename or drop the columns shown.
        if case .success(let p) = result, p.status == "accepted", shown == p.ref { await reloadRows() }
        return result
    }

    // MARK: Snapshots and retired tables

    public func loadBackups() async -> String? {
        do {
            backups = try await client.tableBackups()
            return nil
        } catch {
            return Self.describe(error)
        }
    }

    /// Takes a snapshot of tables.db now (and reads the list of them again when it is shown).
    public func snapshot() async -> Result<TableBackup, TablesProblem> {
        busy.insert("snapshot")
        defer { busy.remove("snapshot") }
        do {
            let b = try await client.snapshotTables()
            if backups != nil { _ = await loadBackups() }
            return .success(b)
        } catch {
            return .failure(TablesProblem(Self.describe(error)))
        }
    }

    public func loadRetired() async -> String? {
        do {
            retired = try await client.retiredTables()
            return nil
        } catch {
            return Self.describe(error)
        }
    }

    /// Removes a retired table's rows for good. Returns the problem, nil when done.
    public func drop(_ table: String) async -> String? {
        busy.insert("drop-\(table)")
        defer { busy.remove("drop-\(table)") }
        do {
            try await client.dropTable(table)
        } catch {
            return Self.describe(error)
        }
        _ = await loadRetired()
        return nil
    }

    public func clear() {
        generation += 1
        tables = []
        proposals = []
        loaded = false
        unsupported = false
        problem = nil
        shown = nil
        order = []
        filter = [:]
        rows = []
        more = false
        nextOffset = nil
        untrusted = nil
        note = nil
        matching = nil
        loadingRows = false
        rowsProblem = nil
        decisionProblems = [:]
        backups = nil
        retired = []
    }

    public nonisolated static let noTablesAPI = "This core has no tables yet — update Stormo."

    /// A failed call as a person reads it: the core's own explanation when it gave one.
    public nonisolated static func describe(_ error: Error) -> String {
        switch error {
        case CoreClient.Failure.refused(_, let message): message
        case CoreClient.Failure.notFound: noTablesAPI
        case CoreClient.Failure.unreachable: "The core does not answer."
        case CoreClient.Failure.status(let code): "The core answered HTTP \(code)."
        default: error.localizedDescription
        }
    }
}

/// Why a tables call failed, in the core's words.
public struct TablesProblem: Error, Equatable, Sendable {
    public let message: String
    public init(_ message: String) { self.message = message }
}
