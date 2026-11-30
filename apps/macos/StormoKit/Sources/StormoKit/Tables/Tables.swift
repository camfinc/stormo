import Foundation

// Shared tables (`/api/tables`): tables agents declare under `tables:` in their agent.yaml (or
// propose), kept by the core in tables.db. People reach the ones whose access lets them, with the
// owner's or a personal token. Rows can name clients: nothing here is cached.

/// How far someone reaches a table: none < read < write.
public enum TableLevel: String, Codable, Sendable, Hashable, CaseIterable {
    case none, read, write

    /// A level this app does not know reads as none.
    public init(from decoder: Decoder) throws {
        self = TableLevel(rawValue: (try? decoder.singleValueContainer().decode(String.self)) ?? "") ?? .none
    }
}

/// Who besides its agent reaches a table: the agents of its unit, every agent, people.
public struct TableAccess: Codable, Sendable, Equatable, Hashable {
    public var unit: TableLevel
    public var group: TableLevel
    public var people: TableLevel

    public init(unit: TableLevel = .none, group: TableLevel = .none, people: TableLevel = .none) {
        self.unit = unit
        self.group = group
        self.people = people
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        unit = try c.decodeIfPresent(TableLevel.self, forKey: .unit) ?? .none
        group = try c.decodeIfPresent(TableLevel.self, forKey: .group) ?? .none
        people = try c.decodeIfPresent(TableLevel.self, forKey: .people) ?? .none
    }

    /// "Unit: write · Group: read · People: read", leaving out who has none; "Its agent only".
    public var summary: String {
        let parts = [("Unit", unit), ("Group", group), ("People", people)]
            .filter { $0.1 != .none }
            .map { "\($0.0): \($0.1.rawValue)" }
        return parts.isEmpty ? "Its agent only" : parts.joined(separator: " · ")
    }
}

/// The kinds of value a column holds.
public enum TableColumnType: String, Sendable, CaseIterable {
    case text, integer, number, bool, time, json
}

/// One column of a table, declared or the core's own (`_id`, `_created`, `_at`, `_by`).
public struct TableColumnInfo: Codable, Sendable, Equatable, Hashable, Identifiable {
    public var name: String
    /// text | integer | number | bool | time | json
    public var type: String
    public var required: Bool
    public var description: String?
    /// Its previous name (the core renames it, keeping its values).
    public var was: String?
    public var id: String { name }

    public init(name: String, type: String, required: Bool = false, description: String? = nil, was: String? = nil) {
        self.name = name
        self.type = type
        self.required = required
        self.description = description
        self.was = was
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        name = try c.decode(String.self, forKey: .name)
        type = try c.decodeIfPresent(String.self, forKey: .type) ?? "text"
        required = try c.decodeIfPresent(Bool.self, forKey: .required) ?? false
        description = try c.decodeIfPresent(String.self, forKey: .description)
        was = try c.decodeIfPresent(String.self, forKey: .was)
    }

    /// The type as the app handles it; one it does not know is treated as text.
    public var kind: TableColumnType { TableColumnType(rawValue: type) ?? .text }

    /// The core's own columns on every row: filterable and sortable like declared ones.
    public static let system: [TableColumnInfo] = [
        TableColumnInfo(name: "_id", type: "integer", description: "The row's id"),
        TableColumnInfo(name: "_created", type: "time", description: "When the row was added"),
        TableColumnInfo(name: "_at", type: "time", description: "When the row last changed"),
        TableColumnInfo(name: "_by", type: "text", description: "Who last wrote it"),
    ]

    public var isSystem: Bool { name.hasPrefix("_") }

    /// A header for it: the declared name, or a word for the core's own.
    public var title: String {
        switch name {
        case "_id": "ID"
        case "_created": "Created"
        case "_at": "Changed"
        case "_by": "By"
        default: name
        }
    }
}

/// A table a person can reach (`GET /api/tables`, `GET /api/tables/retired`).
public struct TableInfo: Codable, Sendable, Equatable, Identifiable {
    /// `<agent>.<name>`.
    public var table: String
    public var owner: String
    public var name: String
    public var description: String?
    public var columns: [TableColumnInfo]
    /// The columns that identify a row: a put with an existing key updates that row.
    public var key: [String]?
    public var indexes: [[String]]?
    public var access: TableAccess
    /// How far the caller reaches it.
    public var level: TableLevel
    /// Its rows hold input from outside the swarm: reading any marks an agent's run.
    public var untrusted: Bool
    public var rows: Int64
    /// RFC 3339: the last change to a row (a retired table: when it was retired).
    public var updated: String?
    /// Why its latest definition is not applied (it keeps the one before).
    public var error: String?
    public var id: String { table }

    public init(table: String, owner: String, name: String, description: String? = nil, columns: [TableColumnInfo] = [],
                key: [String]? = nil, indexes: [[String]]? = nil, access: TableAccess = TableAccess(), level: TableLevel = .read,
                untrusted: Bool = false, rows: Int64 = 0, updated: String? = nil, error: String? = nil) {
        self.table = table; self.owner = owner; self.name = name; self.description = description; self.columns = columns
        self.key = key; self.indexes = indexes; self.access = access; self.level = level
        self.untrusted = untrusted; self.rows = rows; self.updated = updated; self.error = error
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        table = try c.decode(String.self, forKey: .table)
        let (o, n) = Self.split(table)
        owner = try c.decodeIfPresent(String.self, forKey: .owner) ?? o
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? n
        description = try c.decodeIfPresent(String.self, forKey: .description)
        columns = try c.decodeIfPresent([TableColumnInfo].self, forKey: .columns) ?? []
        key = try c.decodeIfPresent([String].self, forKey: .key)
        indexes = try c.decodeIfPresent([[String]].self, forKey: .indexes)
        access = try c.decodeIfPresent(TableAccess.self, forKey: .access) ?? TableAccess()
        level = try c.decodeIfPresent(TableLevel.self, forKey: .level) ?? .none
        untrusted = try c.decodeIfPresent(Bool.self, forKey: .untrusted) ?? false
        rows = try c.decodeIfPresent(Int64.self, forKey: .rows) ?? 0
        updated = try c.decodeIfPresent(String.self, forKey: .updated)
        error = try c.decodeIfPresent(String.self, forKey: .error)
    }

    static func split(_ ref: String) -> (String, String) {
        guard let dot = ref.firstIndex(of: ".") else { return ("", ref) }
        return (String(ref[..<dot]), String(ref[ref.index(after: dot)...]))
    }

    public var canWrite: Bool { level == .write }
    public var updatedDate: Date? { updated.flatMap(TableValue.date(from:)) }
    public var keyColumns: [String] { key ?? [] }

    public func column(_ name: String) -> TableColumnInfo? {
        columns.first { $0.name == name } ?? TableColumnInfo.system.first { $0.name == name }
    }
}

/// A table's definition as an agent proposes it (agent.yaml `tables:` entry).
public struct TableDefinition: Codable, Sendable, Equatable {
    public var name: String
    public var description: String?
    public var columns: [TableColumnInfo]
    public var key: [String]?
    public var indexes: [[String]]?
    public var access: TableAccess
    public var untrusted: Bool?
    /// The table's previous name (the core renames it, keeping its rows).
    public var was: String?

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        description = try c.decodeIfPresent(String.self, forKey: .description)
        columns = try c.decodeIfPresent([TableColumnInfo].self, forKey: .columns) ?? []
        key = try c.decodeIfPresent([String].self, forKey: .key)
        indexes = try c.decodeIfPresent([[String]].self, forKey: .indexes)
        access = try c.decodeIfPresent(TableAccess.self, forKey: .access) ?? TableAccess()
        untrusted = try c.decodeIfPresent(Bool.self, forKey: .untrusted)
        was = try c.decodeIfPresent(String.self, forKey: .was)
    }
}

/// An agent's proposal to add, change or remove one of its tables, for a person to decide.
public struct TableProposal: Codable, Sendable, Equatable, Identifiable {
    public var id: Int64
    public var owner: String
    /// The table's name, without its agent (`ref` has both).
    public var table: String
    public var definition: TableDefinition?
    /// It takes the table away (its rows are kept as a retired table).
    public var remove: Bool
    public var reason: String
    public var changes: [String]
    /// It lets more agents or people reach the table than now.
    public var widens: Bool
    /// Why the run that proposed it was marked (it held input from outside the swarm).
    public var untrusted: String?
    public var created: String
    /// open | accepted | rejected | superseded | failed
    public var status: String
    public var decided: String?
    public var decidedBy: String?
    public var note: String?

    enum CodingKeys: String, CodingKey {
        case id, owner, table, definition, remove, reason, changes, widens, untrusted, created, status, decided, note
        case decidedBy = "decided_by"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        owner = try c.decodeIfPresent(String.self, forKey: .owner) ?? ""
        table = try c.decodeIfPresent(String.self, forKey: .table) ?? ""
        definition = try c.decodeIfPresent(TableDefinition.self, forKey: .definition)
        remove = try c.decodeIfPresent(Bool.self, forKey: .remove) ?? false
        reason = try c.decodeIfPresent(String.self, forKey: .reason) ?? ""
        changes = try c.decodeIfPresent([String].self, forKey: .changes) ?? []
        widens = try c.decodeIfPresent(Bool.self, forKey: .widens) ?? false
        untrusted = try c.decodeIfPresent(String.self, forKey: .untrusted).flatMap { $0.isEmpty ? nil : $0 }
        created = try c.decodeIfPresent(String.self, forKey: .created) ?? ""
        status = try c.decodeIfPresent(String.self, forKey: .status) ?? "open"
        decided = try c.decodeIfPresent(String.self, forKey: .decided)
        decidedBy = try c.decodeIfPresent(String.self, forKey: .decidedBy)
        note = try c.decodeIfPresent(String.self, forKey: .note)
    }

    /// `<agent>.<table>`.
    public var ref: String { owner + "." + table }
    public var isOpen: Bool { status == "open" }
    public var createdDate: Date? { TableValue.date(from: created) }
}

/// `GET /api/tables`: the tables a person reaches and the open proposals (decided ones with all=1).
public struct TablesList: Codable, Sendable, Equatable {
    public var tables: [TableInfo]
    public var proposals: [TableProposal]

    public init(tables: [TableInfo] = [], proposals: [TableProposal] = []) {
        self.tables = tables
        self.proposals = proposals
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        tables = try c.decodeIfPresent([TableInfo].self, forKey: .tables) ?? []
        proposals = try c.decodeIfPresent([TableProposal].self, forKey: .proposals) ?? []
    }
}

/// One row: every column it carries by name, the core's `_id`, `_created`, `_at`, `_by` (and
/// `_untrusted` when it was written from outside input) included. The wire has no column order
/// (the core writes a map), so `keys` puts the core's columns first and the rest by name; a view
/// takes its order from the table's declared columns.
public struct TableRecord: Codable, Sendable, Equatable, Identifiable {
    public var values: [String: JSONValue]
    public var keys: [String]

    public init(_ values: [String: JSONValue]) {
        self.values = values
        let system = ["_id", "_created", "_at", "_by", "_untrusted"].filter { values[$0] != nil }
        keys = system + values.keys.filter { !system.contains($0) }.sorted()
    }

    struct Key: CodingKey {
        var stringValue: String
        var intValue: Int? { nil }
        init(stringValue: String) { self.stringValue = stringValue }
        init?(intValue: Int) { nil }
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: Key.self)
        var v: [String: JSONValue] = [:]
        for k in c.allKeys { v[k.stringValue] = try c.decode(JSONValue.self, forKey: k) }
        self.init(v)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: Key.self)
        for k in keys { try c.encode(values[k] ?? .null, forKey: Key(stringValue: k)) }
    }

    public subscript(column: String) -> JSONValue? { values[column] }

    public var id: Int64 { values["_id"]?.int ?? 0 }
    /// Why the row is marked: written from input outside the swarm, or in a table that holds it.
    public var untrusted: String? { values["_untrusted"]?.string.flatMap { $0.isEmpty ? nil : $0 } }
    public var by: String? { values["_by"]?.string }
    public var created: Date? { values["_created"]?.string.flatMap(TableValue.date(from:)) }
    public var at: Date? { values["_at"]?.string.flatMap(TableValue.date(from:)) }
}

/// `GET /api/tables/rows`: a page of rows.
public struct TableRowsPage: Codable, Sendable, Equatable {
    public var table: String
    public var rows: [TableRecord]
    public var more: Bool
    /// The offset of the next page when `more`.
    public var nextOffset: Int?
    /// Why rows on the page are marked (the first such reason).
    public var untrusted: String?
    /// Marked rows left out (an agent's runtime that cannot be marked; never a person).
    public var withheld: Int?
    public var note: String?

    enum CodingKeys: String, CodingKey {
        case table, rows, more, untrusted, withheld, note
        case nextOffset = "next_offset"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        table = try c.decodeIfPresent(String.self, forKey: .table) ?? ""
        rows = try c.decodeIfPresent([TableRecord].self, forKey: .rows) ?? []
        more = try c.decodeIfPresent(Bool.self, forKey: .more) ?? false
        nextOffset = try c.decodeIfPresent(Int.self, forKey: .nextOffset)
        untrusted = try c.decodeIfPresent(String.self, forKey: .untrusted).flatMap { $0.isEmpty ? nil : $0 }
        withheld = try c.decodeIfPresent(Int.self, forKey: .withheld)
        note = try c.decodeIfPresent(String.self, forKey: .note)
    }
}

/// `GET /api/tables/count`: how many rows match, and counts by group (largest first).
public struct TableCount: Codable, Sendable, Equatable {
    public var table: String
    public var count: Int64
    /// Each group: the grouped columns' values and `count`.
    public var groups: [[String: JSONValue]]
    public var more: Bool
    public var untrusted: String?

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        table = try c.decodeIfPresent(String.self, forKey: .table) ?? ""
        count = try c.decodeIfPresent(Int64.self, forKey: .count) ?? 0
        groups = try c.decodeIfPresent([[String: JSONValue]].self, forKey: .groups) ?? []
        more = try c.decodeIfPresent(Bool.self, forKey: .more) ?? false
        untrusted = try c.decodeIfPresent(String.self, forKey: .untrusted).flatMap { $0.isEmpty ? nil : $0 }
    }
}

/// `POST /api/tables/rows`: what a put did.
public struct TablePutResult: Codable, Sendable, Equatable {
    public var table: String
    public var inserted: Int
    public var updated: Int
    public var ids: [Int64]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        table = try c.decodeIfPresent(String.self, forKey: .table) ?? ""
        inserted = try c.decodeIfPresent(Int.self, forKey: .inserted) ?? 0
        updated = try c.decodeIfPresent(Int.self, forKey: .updated) ?? 0
        ids = try c.decodeIfPresent([Int64].self, forKey: .ids) ?? []
    }
}

/// `POST /api/tables/delete`: how many rows went.
public struct TableDeleteResult: Codable, Sendable, Equatable {
    public var table: String
    public var deleted: Int64

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        table = try c.decodeIfPresent(String.self, forKey: .table) ?? ""
        deleted = try c.decodeIfPresent(Int64.self, forKey: .deleted) ?? 0
    }
}

/// A snapshot of tables.db the core keeps (hourly, manual, pre-migrate, pre-rename, pre-drop,
/// pre-restore).
public struct TableBackup: Codable, Sendable, Equatable, Identifiable {
    public var file: String
    public var path: String
    public var at: String
    public var kind: String
    public var bytes: Int64
    public var id: String { file }
    public var date: Date? { TableValue.date(from: at) }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        file = try c.decodeIfPresent(String.self, forKey: .file) ?? ""
        path = try c.decodeIfPresent(String.self, forKey: .path) ?? file
        at = try c.decodeIfPresent(String.self, forKey: .at) ?? ""
        kind = try c.decodeIfPresent(String.self, forKey: .kind) ?? ""
        bytes = try c.decodeIfPresent(Int64.self, forKey: .bytes) ?? 0
    }
}

/// `GET /api/tables/backups`: where the snapshots are and which there are.
public struct TableBackupList: Codable, Sendable, Equatable {
    public var dir: String
    public var backups: [TableBackup]

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        dir = try c.decodeIfPresent(String.self, forKey: .dir) ?? ""
        backups = try c.decodeIfPresent([TableBackup].self, forKey: .backups) ?? []
    }
}

// MARK: Reading rows

/// A read of a table's rows (`GET /api/tables/rows`).
public struct TableRowsQuery: Sendable, Equatable {
    public var table: String
    /// `{"col": value}` is equality; `{"col": {"contains"|"gt"|…: value}}` an operator. Conditions AND.
    public var filter: [String: JSONValue]
    /// Columns to sort by, `-col` descending.
    public var order: [String]
    /// Columns to return (empty: every declared one).
    public var columns: [String]
    public var limit: Int
    public var offset: Int

    public init(table: String, filter: [String: JSONValue] = [:], order: [String] = [], columns: [String] = [], limit: Int = 100, offset: Int = 0) {
        self.table = table
        self.filter = filter
        self.order = order
        self.columns = columns
        self.limit = limit
        self.offset = offset
    }

    /// The query's parameters, in order, empty ones left out.
    public var parameters: [(String, String)] {
        var p: [(String, String)] = [("table", table)]
        if !filter.isEmpty, let w = TableRowsQuery.json(.object(filter)) { p.append(("where", w)) }
        if !order.isEmpty { p.append(("order", order.joined(separator: ","))) }
        if !columns.isEmpty { p.append(("columns", columns.joined(separator: ","))) }
        if limit > 0 { p.append(("limit", String(min(limit, 500)))) }
        if offset > 0 { p.append(("offset", String(offset))) }
        return p
    }

    /// `["a", "-b"]` from (column, descending) pairs, each column once.
    public static func order(_ sorts: [(column: String, descending: Bool)]) -> [String] {
        var seen = Set<String>()
        return sorts.compactMap { s in seen.insert(s.column).inserted ? (s.descending ? "-" : "") + s.column : nil }
    }

    /// Compact JSON, keys sorted.
    static func json(_ v: JSONValue) -> String? {
        let e = JSONEncoder()
        e.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        return (try? e.encode(v)).flatMap { String(data: $0, encoding: .utf8) }
    }

    /// `a=b&c=d`, percent-encoded so the core's Go reads back exactly what was sent: `+` would be
    /// a space and `;` a separator it refuses, so both are escaped with `&` and `=`.
    static func encode(_ parameters: [(String, String)]) -> String {
        var allowed = CharacterSet.urlQueryAllowed
        allowed.remove(charactersIn: "+&=;")
        let esc = { (s: String) in s.addingPercentEncoding(withAllowedCharacters: allowed) ?? s }
        return parameters.map { esc($0.0) + "=" + esc($0.1) }.joined(separator: "&")
    }
}

/// The filter bar: what a column and the typed text ask the core for.
public enum TableFilter {
    /// `{"contains": text}` on a text column (any case); equality on the others, sent as the typed
    /// text for the core to read by the column's type (a JSON column: the JSON typed, else the
    /// text). nil when nothing is typed.
    public static func condition(_ column: TableColumnInfo, text raw: String) -> JSONValue? {
        let text = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty else { return nil }
        switch column.kind {
        case .text: return .object(["contains": .string(text)])
        case .json: return (try? JSONDecoder().decode(JSONValue.self, from: Data(text.utf8))) ?? .string(text)
        case .bool:
            switch text.lowercased() {
            case "yes", "y", "on", "true", "1": return .bool(true)
            case "no", "n", "off", "false", "0": return .bool(false)
            default: return .string(text)
            }
        case .integer, .number, .time: return .string(text)
        }
    }

    /// The where object for one column and its text, empty when nothing is typed.
    public static func filter(_ column: TableColumnInfo, text: String) -> [String: JSONValue] {
        condition(column, text: text).map { [column.name: $0] } ?? [:]
    }
}

// MARK: Values

/// Reading and showing a cell's value by its column's type.
public enum TableValue {
    /// An RFC 3339 time, with or without fractional seconds.
    public static func date(from s: String) -> Date? {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f.date(from: s) ?? ISO8601DateFormatter().date(from: s)
    }

    /// A time as the core reads it back: UTC, milliseconds.
    public static func string(from date: Date) -> String {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        f.timeZone = TimeZone(identifier: "UTC")
        return f.string(from: date)
    }

    /// The value as one line of text; nil for no value. Times stay as the core gives them (a view
    /// formats `date(from:)` for the person's locale); JSON is compact with sorted keys.
    public static func text(_ v: JSONValue?, type: TableColumnType) -> String? {
        guard let v, v != .null else { return nil }
        switch (type, v) {
        case (_, .string(let s)): return s
        case (_, .bool(let b)): return b ? "Yes" : "No"
        case (_, .int(let i)): return String(i)
        case (_, .double(let d)): return number(d)
        default: return TableRowsQuery.json(v) ?? ""
        }
    }

    /// A number without a needless `.0`.
    static func number(_ d: Double) -> String {
        if d.rounded() == d, abs(d) < 1e15 { return String(Int64(d)) }
        return String(d)
    }

    /// JSON for the editor: indented, keys sorted.
    public static func pretty(_ v: JSONValue) -> String {
        let e = JSONEncoder()
        e.outputFormatting = [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes]
        return (try? e.encode(v)).flatMap { String(data: $0, encoding: .utf8) } ?? ""
    }
}

/// One column's field in the add or edit form. Text, numbers and JSON are typed; a yes/no or a
/// time is nil when the row has no value, so an optional column can be left (or set back) empty.
public struct TableFieldDraft: Sendable, Equatable {
    public var text: String
    public var flag: Bool?
    public var date: Date?

    public init(text: String = "", flag: Bool? = nil, date: Date? = nil) {
        self.text = text
        self.flag = flag
        self.date = date
    }

    /// The field for a row's value (nil or null: empty).
    public init(_ column: TableColumnInfo, value: JSONValue?) {
        self.init()
        guard let value, value != .null else { return }
        switch column.kind {
        case .text, .integer, .number: text = TableValue.text(value, type: column.kind) ?? ""
        case .json: text = TableValue.pretty(value)
        case .bool: flag = value.bool ?? (value.int.map { $0 != 0 })
        case .time: date = value.string.flatMap(TableValue.date(from:))
        }
    }

    /// The field of a new row: empty, but a required yes/no starts at No and a required time now.
    public static func new(_ column: TableColumnInfo, now: Date = Date()) -> TableFieldDraft {
        switch column.kind {
        case .bool where column.required: TableFieldDraft(flag: false)
        case .time where column.required: TableFieldDraft(date: Date(timeIntervalSince1970: (now.timeIntervalSince1970 / 60).rounded(.down) * 60))
        default: TableFieldDraft()
        }
    }

    public enum Problem: Error, Equatable, Sendable {
        case required
        case notInteger
        case notNumber
        case notJSON(String)

        public var message: String {
            switch self {
            case .required: "Required"
            case .notInteger: "A whole number, like 42"
            case .notNumber: "A number, like 3.5"
            case .notJSON(let why): "Not JSON: \(why)"
            }
        }
    }

    /// What the field sends: `.null` when empty, or why it can't be sent.
    public func value(for column: TableColumnInfo) -> Result<JSONValue, Problem> {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        let v: JSONValue
        switch column.kind {
        case .text:
            v = text.isEmpty ? .null : .string(text)
        case .integer:
            if trimmed.isEmpty { v = .null } else if let i = Int64(trimmed) { v = .int(i) } else { return .failure(.notInteger) }
        case .number:
            if trimmed.isEmpty {
                v = .null
            } else if let d = Double(trimmed), d.isFinite {
                v = .double(d)
            } else {
                return .failure(.notNumber)
            }
        case .bool:
            v = flag.map(JSONValue.bool) ?? .null
        case .time:
            v = date.map { .string(TableValue.string(from: $0)) } ?? .null
        case .json:
            if trimmed.isEmpty {
                v = .null
            } else {
                do {
                    v = try JSONDecoder().decode(JSONValue.self, from: Data(trimmed.utf8))
                } catch {
                    return .failure(.notJSON(Self.jsonProblem(error)))
                }
            }
        }
        if v == .null && column.required { return .failure(.required) }
        return .success(v)
    }

    static func jsonProblem(_ error: Error) -> String {
        if case DecodingError.dataCorrupted(let c) = error {
            let underlying = (c.underlyingError as NSError?)?.userInfo[NSDebugDescriptionErrorKey] as? String
            return underlying ?? c.debugDescription
        }
        return error.localizedDescription
    }

    /// The row a form sends: a new row gets every column with a value; an edit `_id` and the
    /// columns changed from `initial` (a cleared one as null). nil when a field can't be sent.
    public static func row(columns: [TableColumnInfo], drafts: [String: TableFieldDraft], initial: [String: TableFieldDraft]?, id: Int64?) -> [String: JSONValue]? {
        var row: [String: JSONValue] = [:]
        for c in columns {
            let d = drafts[c.name] ?? TableFieldDraft()
            if let initial, d == (initial[c.name] ?? TableFieldDraft()) { continue }
            guard case .success(let v) = d.value(for: c) else { return nil }
            if initial == nil && v == .null { continue }
            row[c.name] = v
        }
        if let id { row["_id"] = .int(id) }
        return row
    }
}

// MARK: Calls

extension CoreClient {
    /// The tables a person reaches and the open proposals (`all`: decided ones too).
    public func tables(all: Bool = false) async throws -> TablesList {
        try JSONDecoder().decode(TablesList.self, from: try await tableCall(tablesRequest(all: all)))
    }

    public func tableRows(_ query: TableRowsQuery) async throws -> TableRowsPage {
        try JSONDecoder().decode(TableRowsPage.self, from: try await tableCall(tableRowsRequest(query)))
    }

    /// How many rows match `filter`; with `by`, counts by those columns.
    public func tableCount(table: String, filter: [String: JSONValue] = [:], by: [String] = []) async throws -> TableCount {
        try JSONDecoder().decode(TableCount.self, from: try await tableCall(tableCountRequest(table: table, filter: filter, by: by)))
    }

    /// Adds rows, or updates them: a row with `_id` updates that row, one with the table's key
    /// columns the row with that key (only the columns it names change). Needs write level.
    public func putTableRows(_ rows: [[String: JSONValue]], table: String) async throws -> TablePutResult {
        try JSONDecoder().decode(TablePutResult.self, from: try await tableCall(putTableRowsRequest(rows, table: table)))
    }

    /// Deletes rows by id; answers how many went.
    public func deleteTableRows(ids: [Int64], table: String) async throws -> Int64 {
        try await deleteTableRows(try deleteTableRowsRequest(table: table, ids: ids, filter: nil))
    }

    /// Deletes the rows `filter` matches; answers how many went.
    public func deleteTableRows(matching filter: [String: JSONValue], table: String) async throws -> Int64 {
        try await deleteTableRows(try deleteTableRowsRequest(table: table, ids: nil, filter: filter))
    }

    private func deleteTableRows(_ r: URLRequest) async throws -> Int64 {
        try JSONDecoder().decode(TableDeleteResult.self, from: try await tableCall(r)).deleted
    }

    /// Accepts (writes the definition into the agent's agent.yaml; the core then creates or migrates
    /// the table) or rejects an open proposal.
    public func decideTableProposal(_ id: Int64, accept: Bool, note: String = "") async throws -> TableProposal {
        try JSONDecoder().decode(TableProposal.self, from: try await tableCall(decideTableProposalRequest(id, accept: accept, note: note)))
    }

    /// Tables gone from their agent's agent.yaml whose rows are kept (`{tables}`: a list without
    /// proposals; `updated` is when each was retired).
    public func retiredTables() async throws -> [TableInfo] {
        try JSONDecoder().decode(TablesList.self, from: try await tableCall(URLRequest(url: base.appending(path: "api/tables/retired")))).tables
    }

    /// Removes a retired table's rows for good (the core takes a pre-drop snapshot first).
    public func dropTable(_ table: String) async throws {
        _ = try await tableCall(try tablePost("api/tables/drop", body: ["table": table]))
    }

    public func tableBackups() async throws -> TableBackupList {
        try JSONDecoder().decode(TableBackupList.self, from: try await tableCall(URLRequest(url: base.appending(path: "api/tables/backups"))))
    }

    /// Takes a snapshot of tables.db now.
    public func snapshotTables() async throws -> TableBackup {
        var r = URLRequest(url: base.appending(path: "api/tables/backups"))
        r.httpMethod = "POST"
        return try JSONDecoder().decode(TableBackup.self, from: try await tableCall(r))
    }

    // Requests, apart so tests can read what goes on the wire.

    func tablesRequest(all: Bool) -> URLRequest {
        tableGet("api/tables", all ? [("all", "1")] : [])
    }

    func tableRowsRequest(_ q: TableRowsQuery) -> URLRequest {
        tableGet("api/tables/rows", q.parameters)
    }

    func tableCountRequest(table: String, filter: [String: JSONValue], by: [String]) -> URLRequest {
        var p: [(String, String)] = [("table", table)]
        if !filter.isEmpty, let w = TableRowsQuery.json(.object(filter)) { p.append(("where", w)) }
        if !by.isEmpty { p.append(("by", by.joined(separator: ","))) }
        return tableGet("api/tables/count", p)
    }

    func putTableRowsRequest(_ rows: [[String: JSONValue]], table: String) throws -> URLRequest {
        struct Body: Encodable { let table: String; let rows: [[String: JSONValue]] }
        return try tablePost("api/tables/rows", body: Body(table: table, rows: rows))
    }

    func deleteTableRowsRequest(table: String, ids: [Int64]?, filter: [String: JSONValue]?) throws -> URLRequest {
        struct Body: Encodable {
            let table: String
            let ids: [Int64]?
            let `where`: [String: JSONValue]?
        }
        return try tablePost("api/tables/delete", body: Body(table: table, ids: ids, where: filter))
    }

    func decideTableProposalRequest(_ id: Int64, accept: Bool, note: String) throws -> URLRequest {
        try tablePost("api/tables/proposals/\(id)", body: ["decision": accept ? "accept" : "reject", "note": note])
    }

    private func tableGet(_ path: String, _ parameters: [(String, String)]) -> URLRequest {
        var u = URLComponents(url: base.appending(path: path), resolvingAgainstBaseURL: false)!
        if !parameters.isEmpty { u.percentEncodedQuery = TableRowsQuery.encode(parameters) }
        return URLRequest(url: u.url!)
    }

    private func tablePost(_ path: String, body: some Encodable) throws -> URLRequest {
        var r = URLRequest(url: base.appending(path: path))
        r.httpMethod = "POST"
        r.setValue("application/json", forHTTPHeaderField: "Content-Type")
        let e = JSONEncoder()
        e.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        r.httpBody = try e.encode(body)
        return r
    }

    /// 200 gives the body. Any 404, explained or not, is `notFound`: a core older than tables, which
    /// the page shows as such. Any other answer the core explained is `refused` with its message
    /// (a 400 says what was wrong with the call). Through `raw`: snapshots, accepting a proposal and
    /// dropping a table copy tables.db, longer than the client's short timeout.
    private func tableCall(_ request: URLRequest) async throws -> Data {
        let (data, status) = try await raw(request)
        switch status {
        case 200, 201: return data
        case 404: throw Failure.notFound
        default:
            struct Body: Decodable { struct E: Decodable { let message: String }; let error: E }
            if let b = try? JSONDecoder().decode(Body.self, from: data) { throw Failure.refused(status, b.error.message) }
            throw Failure.status(status)
        }
    }
}
