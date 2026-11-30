import Foundation
import Testing
@testable import StormoKit

@Suite struct Tables {
    // `GET /api/tables` from a core with one table people write, one marked untrusted whose latest
    // definition failed, and an open proposal that widens access.
    static let list = #"""
    {"tables":[
      {"table":"atlas.leads","owner":"atlas","name":"leads","description":"People who asked for a demo.",
       "columns":[{"name":"email","type":"text","required":true,"description":"Their address"},{"name":"score","type":"integer"},
        {"name":"budget","type":"number"},{"name":"called","type":"bool"},{"name":"next_call","type":"time"},{"name":"extra","type":"json","was":"meta"}],
       "key":["email"],"indexes":[["score"]],"access":{"unit":"write","group":"read","people":"write"},"level":"write",
       "rows":12,"updated":"2026-11-29T10:15:00.000Z"},
      {"table":"support.inbox","owner":"support","name":"inbox","columns":[{"name":"text","type":"text"}],
       "access":{"unit":"read","group":"none","people":"read"},"level":"read","untrusted":true,"rows":0,
       "error":"column text: a new required column needs a default"}],
     "proposals":[{"id":7,"owner":"atlas","table":"leads","definition":{"name":"leads","columns":[{"name":"email","type":"text","required":true}],
       "key":["email"],"access":{"unit":"write","group":"write","people":"write"}},"reason":"Support agents need to log calls.",
       "changes":["access.group: read → write"],"widens":true,"untrusted":"a message from outside","created":"2026-11-29T09:00:00.000Z","status":"open"}]}
    """#

    // `GET /api/tables/rows`: two rows, the second written from untrusted input, a next page.
    static let rows = #"""
    {"table":"atlas.leads","rows":[
      {"_id":1,"_created":"2026-11-28T08:00:00.000Z","_at":"2026-11-29T10:15:00.000Z","_by":"atlas","email":"ana@example.com",
       "score":7,"budget":2,"called":true,"next_call":"2026-12-01T09:30:00.000Z","extra":{"tags":["alpha"],"n":1}},
      {"_id":2,"_created":"2026-11-28T09:00:00.000Z","_at":"2026-11-28T09:00:00.000Z","_by":"owner","_untrusted":"a message from outside",
       "email":"bo@example.com","score":null,"budget":1499.5,"called":false,"next_call":null,"extra":null}],
     "more":true,"next_offset":2,"untrusted":"a message from outside"}
    """#

    @Test func decodesTheList() throws {
        let l = try JSONDecoder().decode(TablesList.self, from: Data(Self.list.utf8))
        #expect(l.tables.count == 2 && l.proposals.count == 1)
        let t = l.tables[0]
        #expect(t.table == "atlas.leads" && t.owner == "atlas" && t.name == "leads" && t.canWrite && !t.untrusted)
        #expect(t.columns.map(\.kind) == [.text, .integer, .number, .bool, .time, .json])
        #expect(t.columns[0].required && t.columns[0].description == "Their address" && !t.columns[1].required)
        #expect(t.columns[5].was == "meta")
        #expect(t.keyColumns == ["email"] && t.indexes == [["score"]] && t.rows == 12 && t.error == nil)
        #expect(t.access == TableAccess(unit: .write, group: .read, people: .write))
        #expect(t.access.summary == "Unit: write · Group: read · People: write")
        #expect(t.updatedDate == Date(timeIntervalSince1970: 1_795_947_300))
        let u = l.tables[1]
        #expect(u.untrusted && u.level == .read && !u.canWrite && u.key == nil && u.updated == nil)
        #expect(u.error == "column text: a new required column needs a default")
        #expect(u.access.summary == "Unit: read · People: read")
        #expect(TableAccess().summary == "Its agent only")
        #expect(u.column("_at")?.kind == .time && u.column("nope") == nil)

        let p = l.proposals[0]
        #expect(p.id == 7 && p.ref == "atlas.leads" && p.isOpen && p.widens && !p.remove)
        #expect(p.changes == ["access.group: read → write"] && p.reason == "Support agents need to log calls.")
        #expect(p.untrusted == "a message from outside" && p.createdDate != nil)
        #expect(p.definition?.access.group == .write && p.definition?.columns.first?.name == "email" && p.definition?.key == ["email"])
    }

    @Test func nullListsAndOmittedFieldsStillDecode() throws {
        // Go writes a nil slice as null; omitempty leaves out the rest.
        let sparse = #"{"tables":null,"proposals":null}"#
        #expect(try JSONDecoder().decode(TablesList.self, from: Data(sparse.utf8)) == TablesList())
        let t = try JSONDecoder().decode(TableInfo.self, from: Data(#"{"table":"atlas.notes","columns":null,"access":{"unit":"","group":"read","people":"admin"},"level":"read","rows":3}"#.utf8))
        #expect(t.owner == "atlas" && t.name == "notes" && t.columns.isEmpty)
        #expect(t.access == TableAccess(unit: .none, group: .read, people: .none), "a level the app does not know reads as none")
        let decided = #"""
        {"id":3,"owner":"atlas","table":"notes","remove":true,"reason":"Not used.","changes":null,"untrusted":"",
         "created":"2026-11-20T00:00:00.000Z","status":"rejected","decided":"2026-11-21T00:00:00.000Z","decided_by":"owner","note":"Still needed."}
        """#
        let p = try JSONDecoder().decode(TableProposal.self, from: Data(decided.utf8))
        #expect(p.remove && p.definition == nil && p.changes.isEmpty && !p.widens && p.untrusted == nil)
        #expect(!p.isOpen && p.decidedBy == "owner" && p.note == "Still needed.")
    }

    @Test func decodesRowsByColumn() throws {
        let page = try JSONDecoder().decode(TableRowsPage.self, from: Data(Self.rows.utf8))
        #expect(page.table == "atlas.leads" && page.more && page.nextOffset == 2 && page.untrusted == "a message from outside")
        #expect(page.withheld == nil && page.note == nil && page.rows.count == 2)
        let a = page.rows[0]
        #expect(a.id == 1 && a.by == "atlas" && a.untrusted == nil)
        #expect(a.keys == ["_id", "_created", "_at", "_by", "budget", "called", "email", "extra", "next_call", "score"])
        #expect(a["email"] == .string("ana@example.com") && a["score"] == .int(7) && a["called"] == .bool(true))
        // An integral number comes as 2: read numbers by .double.
        #expect(a["budget"]?.double == 2)
        #expect(a["extra"] == .object(["tags": .array([.string("alpha")]), "n": .int(1)]))
        #expect(a.at == Date(timeIntervalSince1970: 1_795_947_300) && a.created != nil)
        let b = page.rows[1]
        #expect(b.id == 2 && b.untrusted == "a message from outside" && b.keys.prefix(5) == ["_id", "_created", "_at", "_by", "_untrusted"])
        #expect(b["score"] == .null && b["next_call"] == .null && b["budget"] == .double(1499.5) && b["missing"] == nil)

        let last = try JSONDecoder().decode(TableRowsPage.self, from: Data(#"{"table":"x.y","rows":[],"more":false,"withheld":2,"note":"rows written from untrusted input are left out"}"#.utf8))
        #expect(!last.more && last.nextOffset == nil && last.withheld == 2 && last.rows.isEmpty)
    }

    @Test func decodesCountsPutsAndBackups() throws {
        let c = try JSONDecoder().decode(TableCount.self, from: Data(#"{"table":"atlas.leads","count":12,"groups":[{"called":true,"count":9},{"called":false,"count":3}]}"#.utf8))
        #expect(c.count == 12 && c.groups.count == 2 && c.groups[0]["called"] == .bool(true) && c.groups[0]["count"] == .int(9) && !c.more)
        let plain = try JSONDecoder().decode(TableCount.self, from: Data(#"{"table":"atlas.leads","count":0}"#.utf8))
        #expect(plain.groups.isEmpty && plain.untrusted == nil)

        let put = try JSONDecoder().decode(TablePutResult.self, from: Data(#"{"table":"atlas.leads","inserted":1,"updated":2,"ids":[13,1,2]}"#.utf8))
        #expect(put.inserted == 1 && put.updated == 2 && put.ids == [13, 1, 2])

        let list = #"""
        {"dir":"/tmp/inst/.swarm/core/backups/tables","backups":[
          {"file":"tables-20261129T100000Z-hourly.db","path":"/tmp/inst/.swarm/core/backups/tables/tables-20261129T100000Z-hourly.db",
           "at":"2026-11-29T10:00:00Z","kind":"hourly","bytes":65536}]}
        """#
        let l = try JSONDecoder().decode(TableBackupList.self, from: Data(list.utf8))
        #expect(l.dir.hasSuffix("backups/tables") && l.backups.first?.kind == "hourly" && l.backups.first?.bytes == 65536)
        #expect(l.backups.first?.date == Date(timeIntervalSince1970: 1_795_946_400), "a time without fractional seconds")
        #expect(try JSONDecoder().decode(TableBackupList.self, from: Data(#"{"dir":"/d","backups":null}"#.utf8)).backups.isEmpty)
        let snap = try JSONDecoder().decode(TableBackup.self, from: Data(#"{"file":"tables-20261129T101500Z-manual.db","path":"/d/tables-20261129T101500Z-manual.db","at":"2026-11-29T10:15:00Z","kind":"manual","bytes":4096}"#.utf8))
        #expect(snap.id == "tables-20261129T101500Z-manual.db" && snap.kind == "manual" && snap.date == Date(timeIntervalSince1970: 1_795_947_300))
    }

    @Test func decodesDeletesAndRetiredTables() throws {
        let d = try JSONDecoder().decode(TableDeleteResult.self, from: Data(#"{"table":"atlas.leads","deleted":3}"#.utf8))
        #expect(d.table == "atlas.leads" && d.deleted == 3)

        // `GET /api/tables/retired`: a list without proposals; updated is when it was retired.
        let retired = #"""
        {"tables":[{"table":"atlas.old_leads","owner":"atlas","name":"old_leads","columns":[{"name":"email","type":"text"}],
          "access":{"unit":"read","group":"none","people":"read"},"level":"write","rows":40,"updated":"2026-11-20T08:00:00.000Z"}]}
        """#
        let r = try JSONDecoder().decode(TablesList.self, from: Data(retired.utf8))
        #expect(r.tables.count == 1 && r.proposals.isEmpty && r.tables[0].rows == 40 && r.tables[0].updatedDate != nil)
        #expect(try JSONDecoder().decode(TablesList.self, from: Data(#"{"tables":null}"#.utf8)).tables.isEmpty)
    }

    @Test func queriesGoOnTheWireAsGoReadsThem() throws {
        let client = CoreClient(port: 18600)
        let q = TableRowsQuery(table: "atlas.leads", filter: ["email": .object(["contains": .string("a+b@x.com; c")])],
                               order: TableRowsQuery.order([("score", true), ("email", false), ("score", false)]), limit: 1000, offset: 100)
        #expect(q.order == ["-score", "email"])
        let url = try #require(client.tableRowsRequest(q).url)
        #expect(url.path == "/api/tables/rows")
        let query = try #require(url.query(percentEncoded: true))
        #expect(!query.contains("+") && !query.contains(";"), "a + would reach the core as a space, a ; is refused")
        #expect(query == "table=atlas.leads&where=%7B%22email%22:%7B%22contains%22:%22a%2Bb@x.com%3B%20c%22%7D%7D&order=-score,email&limit=500&offset=100")
        // What the core reads back.
        let items = try #require(URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems)
        #expect(items.first { $0.name == "where" }?.value == #"{"email":{"contains":"a+b@x.com; c"}}"#)

        #expect(client.tablesRequest(all: false).url?.absoluteString == "http://127.0.0.1:18600/api/tables")
        #expect(client.tablesRequest(all: true).url?.query == "all=1")
        let count = try #require(client.tableCountRequest(table: "atlas.leads", filter: ["called": .bool(true)], by: ["score", "called"]).url)
        #expect(count.path == "/api/tables/count" && count.query(percentEncoded: true) == "table=atlas.leads&where=%7B%22called%22:true%7D&by=score,called")
        #expect(TableRowsQuery(table: "a.b", limit: 0).parameters.map(\.0) == ["table"])
    }

    @Test func writesSendOnlyTheDocumentedKeys() throws {
        let client = CoreClient(port: 18600)
        func body(_ r: URLRequest) throws -> String {
            #expect(r.httpMethod == "POST" && r.value(forHTTPHeaderField: "Content-Type") == "application/json")
            return String(decoding: try #require(r.httpBody), as: UTF8.self)
        }
        let put = try client.putTableRowsRequest([["_id": .int(2), "score": .null, "budget": .double(1.5)]], table: "atlas.leads")
        #expect(put.url?.path == "/api/tables/rows")
        #expect(try body(put) == #"{"rows":[{"_id":2,"budget":1.5,"score":null}],"table":"atlas.leads"}"#)
        let byID = try client.deleteTableRowsRequest(table: "atlas.leads", ids: [1, 2], filter: nil)
        let byIDBody = try body(byID)
        #expect(byID.url?.path == "/api/tables/delete" && byIDBody == #"{"ids":[1,2],"table":"atlas.leads"}"#)
        let byFilter = try client.deleteTableRowsRequest(table: "atlas.leads", ids: nil, filter: ["called": .bool(false)])
        #expect(try body(byFilter) == #"{"table":"atlas.leads","where":{"called":false}}"#)
        let decide = try client.decideTableProposalRequest(7, accept: true, note: "")
        let decideBody = try body(decide)
        #expect(decide.url?.path == "/api/tables/proposals/7" && decideBody == #"{"decision":"accept","note":""}"#)
        let reject = try client.decideTableProposalRequest(7, accept: false, note: "too wide")
        #expect(try body(reject) == #"{"decision":"reject","note":"too wide"}"#)
    }

    @Test func theFilterBarAsksContainsOnTextAndEqualityElsewhere() {
        let text = TableColumnInfo(name: "email", type: "text")
        #expect(TableFilter.filter(text, text: "  ana ") == ["email": .object(["contains": .string("ana")])])
        #expect(TableFilter.filter(text, text: "   ").isEmpty)
        #expect(TableFilter.condition(TableColumnInfo(name: "score", type: "integer"), text: "7") == .string("7"))
        #expect(TableFilter.condition(TableColumnInfo(name: "_at", type: "time"), text: "2026-11-29") == .string("2026-11-29"))
        #expect(TableFilter.condition(TableColumnInfo(name: "called", type: "bool"), text: "Yes") == .bool(true))
        #expect(TableFilter.condition(TableColumnInfo(name: "called", type: "bool"), text: "0") == .bool(false))
        let json = TableColumnInfo(name: "extra", type: "json")
        #expect(TableFilter.condition(json, text: #"{"n":1}"#) == .object(["n": .int(1)]))
        #expect(TableFilter.condition(json, text: "alpha") == .string("alpha"))
    }

    @Test func formFieldsSendTypedValuesAndKeepNulls() throws {
        let page = try JSONDecoder().decode(TableRowsPage.self, from: Data(Self.rows.utf8))
        let t = try #require(try JSONDecoder().decode(TablesList.self, from: Data(Self.list.utf8)).tables.first)
        let b = page.rows[1]
        let initial = Dictionary(uniqueKeysWithValues: t.columns.map { ($0.name, TableFieldDraft($0, value: b[$0.name])) })
        #expect(initial["score"] == TableFieldDraft(), "a null integer is an empty field")
        #expect(initial["called"]?.flag == false && initial["next_call"]?.date == nil && initial["budget"]?.text == "1499.5")
        #expect(TableFieldDraft.row(columns: t.columns, drafts: initial, initial: initial, id: b.id) == ["_id": .int(2)], "nothing changed: only the id")

        var drafts = initial
        drafts["score"]?.text = "9"
        drafts["called"]?.flag = nil
        drafts["budget"]?.text = ""
        drafts["next_call"]?.date = Date(timeIntervalSince1970: 1_796_117_400)
        drafts["extra"]?.text = #"{"tags": ["beta"]}"#
        let edit = TableFieldDraft.row(columns: t.columns, drafts: drafts, initial: initial, id: b.id)
        #expect(edit == ["_id": .int(2), "score": .int(9), "called": .null, "budget": .null,
                         "next_call": .string("2026-12-01T09:30:00.000Z"), "extra": .object(["tags": .array([.string("beta")])])])

        drafts["score"]?.text = "nine"
        #expect(TableFieldDraft.row(columns: t.columns, drafts: drafts, initial: initial, id: b.id) == nil)
        #expect(drafts["score"]?.value(for: t.columns[1]) == .failure(.notInteger))
        if case .failure(.notJSON) = TableFieldDraft(text: "{nope").value(for: t.columns[5]) {} else { Issue.record("bad JSON is refused") }
        #expect(TableFieldDraft(text: "1e400").value(for: t.columns[2]) == .failure(.notNumber))

        // A new row: every field with a value, nothing for empty ones; a required one empty is refused.
        var new = Dictionary(uniqueKeysWithValues: t.columns.map { ($0.name, TableFieldDraft.new($0)) })
        #expect(TableFieldDraft.row(columns: t.columns, drafts: new, initial: nil, id: nil) == nil, "email is required")
        new["email"]?.text = "cy@example.com"
        new["budget"]?.text = "12"
        #expect(TableFieldDraft.row(columns: t.columns, drafts: new, initial: nil, id: nil) == ["email": .string("cy@example.com"), "budget": .double(12)])

        let a = page.rows[0]
        #expect(TableFieldDraft(t.columns[5], value: a["extra"]).text == "{\n  \"n\" : 1,\n  \"tags\" : [\n    \"alpha\"\n  ]\n}")
        #expect(TableFieldDraft(t.columns[3], value: .int(1)).flag == true)
        #expect(TableFieldDraft.new(TableColumnInfo(name: "on", type: "bool", required: true)).flag == false)
    }

    @Test func cellsReadAsText() {
        #expect(TableValue.text(.null, type: .text) == nil && TableValue.text(nil, type: .integer) == nil)
        #expect(TableValue.text(.double(2), type: .number) == "2" && TableValue.text(.double(0.25), type: .number) == "0.25")
        #expect(TableValue.text(.bool(true), type: .bool) == "Yes" && TableValue.text(.int(-3), type: .integer) == "-3")
        #expect(TableValue.text(.object(["b": .int(1), "a": .array([])]), type: .json) == #"{"a":[],"b":1}"#)
        #expect(TableValue.string(from: Date(timeIntervalSince1970: 1_796_117_400.25)) == "2026-12-01T09:30:00.250Z")
    }

    @Test func anOlderCoreIsNotAnError() {
        #expect(TablesStore.describe(CoreClient.Failure.notFound) == "This core has no tables yet — update Stormo.")
        #expect(TablesStore.describe(CoreClient.Failure.refused(400, "you can read atlas.leads but not write it")) == "you can read atlas.leads but not write it")
    }
}
