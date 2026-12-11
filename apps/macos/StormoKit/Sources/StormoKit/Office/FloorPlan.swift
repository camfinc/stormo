import CoreGraphics
import Foundation

/// The office floor as geometry, in points with y growing down: each unit an office off one of two
/// hallways, the server room over the lobby in the middle, a desk per agent (docs/core.md §3).
/// Pure: the scene draws it, playback walks it, tests check it.
public struct FloorPlan: Sendable {
    public enum Side: String, Sendable { case left, right }

    public struct Office: Sendable, Identifiable {
        public var unit: FleetUnit
        public var rect: CGRect
        public var side: Side
        public var row: Int
        public var span: Int
        public var hue: String
        public var floor: String
        public var wall: String
        /// The opening to the hallway (in the wall between them).
        public var door: CGRect
        /// Window strips in the outer walls.
        public var windows: [CGRect]
        public var id: String { unit.id }
    }

    public struct Zone: Sendable, Identifiable {
        public enum Kind: String, Sendable { case lounge, huddle, studio, library }
        public var id: String
        public var unit: String
        public var kind: Kind
        public var rect: CGRect

        public init(id: String, unit: String, kind: Kind, rect: CGRect) {
            self.id = id
            self.unit = unit
            self.kind = kind
            self.rect = rect
        }
    }

    public struct Workstation: Sendable, Identifiable {
        /// nil for an open desk.
        public var agent: String?
        public var unit: String
        /// The 156×136 workstation box: desk at the top, chair below.
        public var rect: CGRect
        /// Where the person sits: the chair's centre.
        public var seat: CGPoint
        /// The office it is in, nil in the lobby.
        public var office: String?
        public var id: String { agent ?? "vacant-\(unit)-\(Int(rect.minX))-\(Int(rect.minY))" }
    }

    /// Where a person stands for an activity, and how.
    public struct Spot: Sendable, Equatable {
        public var point: CGPoint
        public var pose: Pose
        public var facing: Facing
        /// Reached through the hallways (lobby) or within the room.
        public var inLobby: Bool
    }

    /// A straight run of wall, as the band of floor it stands on, with the doorways cut through it.
    /// Together they enclose every room, hall and the building (a plan view draws them as walls).
    public struct Wall: Sendable, Equatable {
        public var rect: CGRect
        /// Doorways through it (each inside `rect`, across its full thickness).
        public var openings: [CGRect]
        /// Part of the building's outside shell (windows sit in these).
        public var outer: Bool
        public var vertical: Bool { rect.height > rect.width }
    }

    /// Which storey of the building a plan is (stormo.yaml office.floors), ground floor first. A
    /// building of several has stairs in every lobby; only the ground floor has the server room
    /// (the lobby takes the whole middle column above it) and the way out.
    public struct Storey: Sendable, Equatable {
        public var index: Int
        public var count: Int
        public init(index: Int, count: Int) {
            self.index = index
            self.count = count
        }
        public var ground: Bool { index == 0 }
        public var stairs: Bool { count > 1 }
    }

    /// The building's outline, shared by its storeys so they stack: the inner height and the
    /// office and middle widths. Plan each storey, take the `union` of their footprints, and plan
    /// them again with it.
    public struct Footprint: Sendable, Equatable {
        public var inner: CGFloat
        public var officeWidth: CGFloat
        public var middleWidth: CGFloat
        public func union(_ o: Footprint) -> Footprint {
            Footprint(inner: max(inner, o.inner), officeWidth: max(officeWidth, o.officeWidth), middleWidth: max(middleWidth, o.middleWidth))
        }
    }

    public struct Rack: Sendable {
        public enum Kind: String, Sendable { case net, core, fleet, ups }
        public var kind: Kind
        public var rect: CGRect
    }

    // Workstation and furniture sizes, shared with the scene.
    public static let workstation = CGSize(width: 156, height: 136)
    static let deskGap = CGSize(width: 40, height: 26)
    public static let wallFaceHeight: CGFloat = 26
    static let wall: CGFloat = 8, gap: CGFloat = 6
    /// The hallways' width unless a view asks for another (Studio 3D's are wide enough to walk).
    public static let hallWidth: CGFloat = 44
    static let officeWidth: CGFloat = 437, middleWidth: CGFloat = 398
    /// The chair centre inside a workstation box.
    public static let seatOffset = CGPoint(x: 78, y: 88)
    /// Where the robot stops at someone's desk, from their seat: beside the chair, clear of it.
    public static let robotBeside = CGPoint(x: 62, y: 4)

    public private(set) var size: CGSize = .zero
    public private(set) var offices: [Office] = []
    public private(set) var halls: [Side: CGRect] = [:]
    public private(set) var server: CGRect = .zero
    public private(set) var lobby: CGRect = .zero
    public private(set) var workstations: [Workstation] = []
    public private(set) var zones: [Zone] = []
    /// Each agent's place in `workstations` (the scene asks every frame).
    private var deskIndex: [String: Int] = [:]
    public private(set) var racks: [Rack] = []
    public private(set) var lobbyDoors: [Side: CGRect] = [:]
    public private(set) var serverDoor: CGRect = .zero
    public private(set) var entrance: CGRect = .zero
    public private(set) var walls: [Wall] = []
    /// The hallways' width (points).
    public private(set) var hall: CGFloat = FloorPlan.hallWidth
    /// What walkers go round, as a view draws it (Studio 3D measures its furniture); nil: the
    /// plan's own furniture (walkObstacles).
    public var obstacles: [CGRect]?
    /// The storey this plan is (nil: a building of one).
    public private(set) var storey: Storey?
    /// The outline it was laid out to (see `Footprint`).
    public private(set) var footprint = Footprint(inner: 0, officeWidth: 0, middleWidth: 0)
    /// The spiral stairs in the lobby's front corner, when the building has storeys.
    public private(set) var stairs: CGRect?
    /// Only the ground floor (or a building of one) has the server room, its racks and the robot.
    public var hasServerRoom: Bool { storey?.ground ?? true }
    // Lobby furniture.
    public private(set) var fridge: CGRect = .zero
    public private(set) var counter: CGRect = .zero
    public private(set) var sink: CGRect = .zero
    public private(set) var espresso: CGRect = .zero
    public private(set) var fruit: CGRect = .zero
    public private(set) var cooler: CGRect = .zero
    public private(set) var sofa: CGRect = .zero
    public private(set) var coffeeTable: CGRect = .zero
    public private(set) var cafeTables: [CGRect] = []
    public private(set) var reception: CGRect = .zero
    public private(set) var clocks: [CGRect] = []
    /// How deep each office's back wall is drawn: desks and zones start below it (a style that
    /// draws the wall as a tall face asks for more than `wallFaceHeight`).
    public private(set) var wallReserve: CGFloat = FloorPlan.wallFaceHeight

    /// `clocks` are the world clocks' city names (stormo.yaml office.clocks), for the lobby wall.
    /// `fitting` is the width/height of the view it fills: the floor takes that shape (taller rows,
    /// or wider offices and middle) so it fills the view edge to edge, within `shapes` (beyond them
    /// it is shown with a margin). `wallReserve` is the back wall's depth (see `wallReserve`).
    /// `racksAtBackWall` stands the server racks just in front of the server room's back wall (a
    /// view that draws them in elevation) instead of in the middle of the room. `storey` places it
    /// in a building of several; `footprint` is at least the outline it takes (see `Footprint`).
    public init(units: [FleetUnit], agents: [FleetAgent], look: OfficeLook, clocks: [String] = [], fitting aspect: CGFloat? = nil,
                shapes: ClosedRange<CGFloat> = FloorPlan.aspectRange, wallReserve: CGFloat = FloorPlan.wallFaceHeight,
                racksAtBackWall: Bool = false, storey: Storey? = nil, footprint: Footprint? = nil, hall: CGFloat = FloorPlan.hallWidth) {
        self.wallReserve = max(FloorPlan.wallFaceHeight, wallReserve)
        self.hall = hall
        self.storey = storey.flatMap { $0.count > 1 ? $0 : nil }
        layout(units: units, agents: agents, look: look, clocks: clocks, aspect: aspect, shapes: shapes, racksAtBackWall: racksAtBackWall,
               footprint: footprint)
    }

    /// The stairs' square, and the band of lobby kept clear in front of it.
    static let stairSide: CGFloat = 92, stairBand: CGFloat = 104

    /// The shapes a floor can stretch to; beyond them it is shown with a margin.
    public static let aspectRange: ClosedRange<CGFloat> = 0.6...3.2

    // MARK: Layout

    private static func deskRows(_ n: Int) -> Int { (max(1, n) + 1) / 2 }
    private static func deskBlockHeight(rows: Int) -> CGFloat {
        rows == 0 ? 0 : CGFloat(rows) * workstation.height + CGFloat(rows - 1) * deskGap.height
    }
    private static func rackHeight(_ kind: Rack.Kind, agents: Int) -> CGFloat {
        switch kind {
        case .net: 142
        case .core: 185
        case .fleet: 30 + CGFloat(max(1, agents)) * 18
        case .ups: 110
        }
    }

    private mutating func layout(units: [FleetUnit], agents: [FleetAgent], look: OfficeLook, clocks cities: [String], aspect: CGFloat?,
                                 shapes: ClosedRange<CGFloat>, racksAtBackWall: Bool, footprint minimum: Footprint?) {
        // A unit's head (office.units.<unit>.head) works in an office of their own, the room after
        // the unit's: a unit of its own here (`<unit>~head`, "Head of <unit>"), holding their desk.
        var agents = agents
        var withHeads: [FleetUnit] = []
        for u in units {
            withHeads.append(u)
            guard u.id != "group", let head = look.head(of: u.id),
                  let i = agents.firstIndex(where: { $0.id == head && $0.unit == u.id }) else { continue }
            let room = u.id + OfficeLook.headSuffix
            withHeads.append(FleetUnit(id: room, name: "Head of \(look.shortName(u.name))"))
            agents[i].unit = room
        }
        let rooms = withHeads.filter { $0.id != "group" }
        let roomIDs = Set(rooms.map(\.id))
        let left = rooms.enumerated().filter { $0.offset % 2 == 0 }.map(\.element)
        let right = rooms.enumerated().filter { $0.offset % 2 == 1 }.map(\.element)
        let rows = max(1, left.count, right.count)
        let lobbyAgents = agents.filter { !roomIDs.contains($0.unit) }

        // Row height: every office fits its desks; the middle column fits the server room and lobby.
        let topReserve = wallReserve + 24
        let bottomReserve: CGFloat = 24
        var rowHeight: CGFloat = 320
        for list in [left, right] {
            for (i, u) in list.enumerated() {
                let span = i == list.count - 1 ? rows - i : 1
                let need = topReserve + Self.deskBlockHeight(rows: Self.deskRows(agents.filter { $0.unit == u.id }.count)) + bottomReserve
                rowHeight = max(rowHeight, (need - CGFloat(span - 1) * Self.gap) / CGFloat(span))
            }
        }
        let rackBlock = [Rack.Kind.net, .core, .fleet, .ups].map { Self.rackHeight($0, agents: agents.count) }.max() ?? 0
        let serverNeed = max(330, 70 + rackBlock + 40)
        let lobbyDeskRows = lobbyAgents.isEmpty ? 0 : (lobbyAgents.count + 1) / 2
        let lobbyBlock = Self.deskBlockHeight(rows: lobbyDeskRows) + (lobbyDeskRows > 0 ? 20 : 0) + 50
        let band = storey?.stairs == true ? Self.stairBand : 0
        let lobbyNeed = max(300, 100 + lobbyBlock + 70) + band
        let middleNeed = hasServerRoom ? serverNeed + Self.gap + lobbyNeed : lobbyNeed
        var inner = CGFloat(rows) * rowHeight + CGFloat(rows - 1) * Self.gap
        if inner < middleNeed {
            inner = middleNeed
            rowHeight = (inner - CGFloat(rows - 1) * Self.gap) / CGFloat(rows)
        }

        // Take the view's shape: more height for the rows, or more width for the offices and middle.
        var officeWidth = Self.officeWidth, middleWidth = Self.middleWidth
        if let aspect, aspect > 0 {
            let a = min(max(aspect, shapes.lowerBound), shapes.upperBound)
            let naturalW = 2 * Self.wall + 2 * officeWidth + middleWidth + 2 * hall + 4 * Self.gap
            let naturalH = inner + 2 * Self.wall
            if naturalW / naturalH > a {
                inner = naturalW / a - 2 * Self.wall
                rowHeight = (inner - CGFloat(rows - 1) * Self.gap) / CGFloat(rows)
            } else {
                let extra = naturalH * a - naturalW
                officeWidth += extra * 0.36
                middleWidth += extra * 0.28
            }
        }
        if let minimum {
            if minimum.inner > inner {
                inner = minimum.inner
                rowHeight = (inner - CGFloat(rows - 1) * Self.gap) / CGFloat(rows)
            }
            officeWidth = max(officeWidth, minimum.officeWidth)
            middleWidth = max(middleWidth, minimum.middleWidth)
        }
        footprint = Footprint(inner: inner, officeWidth: officeWidth, middleWidth: middleWidth)
        let x0 = Self.wall
        let xHallL = x0 + officeWidth + Self.gap
        let xMid = xHallL + hall + Self.gap
        let xHallR = xMid + middleWidth + Self.gap
        let xRight = xHallR + hall + Self.gap
        size = CGSize(width: xRight + officeWidth + Self.wall, height: inner + 2 * Self.wall)
        halls = [.left: CGRect(x: xHallL, y: Self.wall, width: hall, height: inner),
                 .right: CGRect(x: xHallR, y: Self.wall, width: hall, height: inner)]

        // Offices, and their desks.
        for (side, list) in [(Side.left, left), (Side.right, right)] {
            for (i, u) in list.enumerated() {
                let span = i == list.count - 1 ? rows - i : 1
                let y = Self.wall + CGFloat(i) * (rowHeight + Self.gap)
                let h = CGFloat(span) * rowHeight + CGFloat(span - 1) * Self.gap
                let rect = CGRect(x: side == .left ? x0 : xRight, y: y, width: officeWidth, height: h)
                let door = side == .left
                    ? CGRect(x: rect.maxX, y: rect.midY - 30, width: Self.gap, height: 60)
                    : CGRect(x: rect.minX - Self.gap, y: rect.midY - 30, width: Self.gap, height: 60)
                var windows = [side == .left
                    ? CGRect(x: rect.minX - Self.wall, y: rect.minY + h * 0.14, width: Self.wall, height: h * 0.72)
                    : CGRect(x: rect.maxX, y: rect.minY + h * 0.14, width: Self.wall, height: h * 0.72)]
                let stripX = side == .left ? rect.minX + rect.width * 0.08 : rect.maxX - rect.width * 0.54
                if i == 0 { windows.append(CGRect(x: stripX, y: rect.minY - Self.wall, width: rect.width * 0.46, height: Self.wall)) }
                if i + span == rows { windows.append(CGRect(x: stripX, y: rect.maxY, width: rect.width * 0.46, height: Self.wall)) }
                offices.append(Office(unit: u, rect: rect, side: side, row: i, span: span, hue: look.hue(unit: u.id),
                                      floor: look.floor(unit: u.id), wall: look.wall(unit: u.id), door: door, windows: windows))
                let members = agents.filter { $0.unit == u.id }.map(\.id)
                let block = Self.deskBlockHeight(rows: Self.deskRows(members.count))
                let zoneKind: Zone.Kind = switch look.wall(unit: u.id) {
                case "map": .huddle
                case "board": .lounge
                case "moodboard": .studio
                default: .library
                }
                var deskAreaTop = rect.minY + topReserve
                if span >= 2, rect.height - (wallReserve + 26 + block + bottomReserve) >= 122 {
                    let zoneWidth = min(rect.width - 56, 310)
                    let upper = CGRect(x: rect.midX - zoneWidth / 2, y: rect.minY + wallReserve + 18,
                                       width: zoneWidth, height: 104)
                    zones.append(Zone(id: "zone-\(u.id)-upper", unit: u.id, kind: zoneKind, rect: upper))
                    deskAreaTop = upper.maxY + 16
                }
                let top = deskAreaTop + (rect.maxY - bottomReserve - deskAreaTop - block) / 2
                placeDesks(members.isEmpty ? [nil] : members.map { Optional($0) }, unit: u.id, office: u.id,
                           centerX: rect.midX, top: top)
                if members.count == 1 {
                    let origin = CGPoint(x: rect.midX + Self.deskGap.width / 2, y: top)
                    zones.append(Zone(id: "zone-\(u.id)-side", unit: u.id, kind: zoneKind,
                                      rect: CGRect(origin: origin, size: Self.workstation)))
                }
            }
        }

        // The middle column: the server room over the lobby (above the ground floor: all lobby).
        if hasServerRoom {
            let serverH = max(serverNeed, min(inner - Self.gap - lobbyNeed, (inner - Self.gap) * 1.1 / 2.1))
            server = CGRect(x: xMid, y: Self.wall, width: middleWidth, height: serverH)
            lobby = CGRect(x: xMid, y: server.maxY + Self.gap, width: middleWidth, height: inner - Self.gap - serverH)
            serverDoor = CGRect(x: server.midX - 30, y: server.maxY, width: 60, height: Self.gap)
        } else {
            lobby = CGRect(x: xMid, y: Self.wall, width: middleWidth, height: inner)
        }
        if band > 0 {
            stairs = CGRect(x: lobby.minX + 14, y: lobby.maxY - 14 - Self.stairSide, width: Self.stairSide, height: Self.stairSide)
        }

        let kinds: [Rack.Kind] = hasServerRoom ? [.net, .core, .fleet, .ups] : []
        let widths: [Rack.Kind: CGFloat] = [.net: 46, .core: 132, .fleet: 74, .ups: 46]
        let totalW = kinds.reduce(CGFloat(0)) { $0 + widths[$1]! } + 9 * CGFloat(kinds.count - 1)
        // Racks stand on one line: centred in the room, or with the tallest just below the back wall.
        let bottom = racksAtBackWall
            ? server.minY + wallReserve + 12 + rackBlock
            : server.minY + 70 + (server.height - 110 + rackBlock) / 2
        var rx = server.midX - totalW / 2
        for k in kinds {
            let h = Self.rackHeight(k, agents: agents.count)
            racks.append(Rack(kind: k, rect: CGRect(x: rx, y: bottom - h, width: widths[k]!, height: h)))
            rx += widths[k]! + 9
        }

        // Lobby: clocks on the top wall beside the sign, or on their own row when they do not fit;
        // the kitchen below them; desks and seating in the middle.
        let clockWidths = cities.map { max(56, CGFloat($0.count) * 5.6 + 22) }
        let clocksWidth = clockWidths.reduce(0, +) + 6 * CGFloat(max(0, clockWidths.count - 1))
        let ownRow = clocksWidth > lobby.width - 190
        if ownRow {
            let spare = max(0, (lobby.width - 28 - clocksWidth) / CGFloat(max(1, clockWidths.count - 1)))
            var cx = lobby.minX + 14
            for w in clockWidths {
                clocks.append(CGRect(x: cx, y: lobby.minY + 38, width: w, height: 30))
                cx += w + 6 + spare
            }
        } else {
            var cx = lobby.maxX - 12
            for w in clockWidths.reversed() {
                clocks.insert(CGRect(x: cx - w, y: lobby.minY + 7, width: w, height: 30), at: 0)
                cx -= w + 6
            }
        }
        let ky = lobby.minY + (ownRow ? 84 : 48)
        fridge = CGRect(x: lobby.minX + 14, y: ky, width: 26, height: 34)
        cooler = CGRect(x: lobby.maxX - 14 - 18, y: ky, width: 18, height: 18)
        counter = CGRect(x: fridge.maxX + 8, y: ky, width: cooler.minX - 8 - fridge.maxX - 8, height: 24)
        sink = CGRect(x: counter.minX + counter.width * 0.14, y: ky + 5, width: 18, height: 13)
        espresso = CGRect(x: counter.minX + counter.width * 0.48, y: ky + 2, width: 14, height: 18)
        fruit = CGRect(x: counter.maxX - counter.width * 0.12 - 15, y: ky + 4, width: 15, height: 15)
        // The stairs' band at the front stays clear.
        let blockTop = lobby.minY + 100 + ((lobby.height - band - 170) - lobbyBlock) / 2
        if !lobbyAgents.isEmpty {
            placeDesks(lobbyAgents.map(\.id), unit: "group", office: nil, centerX: lobby.midX, top: blockTop)
        }
        let seatY = blockTop + lobbyBlock - 25
        let items: [CGFloat] = [50, 84, 34, 50]
        var sx = lobby.midX - (items.reduce(0, +) + 22 * 3) / 2
        for (i, w) in items.enumerated() {
            switch i {
            case 1: sofa = CGRect(x: sx, y: seatY - 15, width: 84, height: 30)
            case 2: coffeeTable = CGRect(x: sx, y: seatY - 10, width: 34, height: 20)
            default: cafeTables.append(CGRect(x: sx + 10, y: seatY - 15, width: 30, height: 30))
            }
            sx += w + 22
        }
        // Reception beside the way in, on the side away from the stairs.
        reception = CGRect(x: stairs == nil ? lobby.midX - 128 : lobby.midX + 48, y: lobby.maxY - 34 - 16, width: 80, height: 16)
        entrance = CGRect(x: lobby.midX - 46, y: lobby.maxY, width: 92, height: Self.wall)
        var doorY = lobby.maxY - lobby.height * 0.3 - 60
        if let stairs { doorY = min(doorY, stairs.minY - 24 - 60) }
        lobbyDoors = [.left: CGRect(x: lobby.minX - Self.gap, y: doorY, width: Self.gap, height: 60),
                      .right: CGRect(x: lobby.maxX, y: doorY, width: Self.gap, height: 60)]
        buildWalls(xHallL: xHallL, xHallR: xHallR, xMid: xMid, middleWidth: middleWidth, inner: inner)
    }

    /// The walls: the shell, the two office columns' hall walls, the middle column's, and the
    /// partitions between stacked rooms, each with its doors.
    private mutating func buildWalls(xHallL: CGFloat, xHallR: CGFloat, xMid: CGFloat, middleWidth: CGFloat, inner: CGFloat) {
        let w = Self.wall, g = Self.gap
        let top = w, bottom = w + inner
        func doors(_ rects: [CGRect], in band: CGRect) -> [CGRect] {
            rects.filter { band.intersects($0) }.map { $0.intersection(band) }.sorted { ($0.minY, $0.minX) < ($1.minY, $1.minX) }
        }
        var list: [Wall] = []
        // The shell: top and bottom run the whole width, the sides between them.
        list.append(Wall(rect: CGRect(x: 0, y: 0, width: size.width, height: w), openings: [], outer: true))
        let base = CGRect(x: 0, y: bottom, width: size.width, height: w)
        list.append(Wall(rect: base, openings: hasServerRoom ? doors([entrance], in: base) : [], outer: true))
        list.append(Wall(rect: CGRect(x: 0, y: top, width: w, height: inner), openings: [], outer: true))
        list.append(Wall(rect: CGRect(x: size.width - w, y: top, width: w, height: inner), openings: [], outer: true))
        // Office columns to their halls, the halls to the middle column.
        let officeDoors = offices.map(\.door), middleDoors = Array(lobbyDoors.values)
        for x in [xHallL - g, xHallR + hall] {
            let band = CGRect(x: x, y: top, width: g, height: inner)
            list.append(Wall(rect: band, openings: doors(officeDoors, in: band), outer: false))
        }
        for x in [xMid - g, xMid + middleWidth] {
            let band = CGRect(x: x, y: top, width: g, height: inner)
            list.append(Wall(rect: band, openings: doors(middleDoors, in: band), outer: false))
        }
        // Between stacked rooms.
        for o in offices where o.rect.maxY < bottom - 1 {
            list.append(Wall(rect: CGRect(x: o.rect.minX, y: o.rect.maxY, width: o.rect.width, height: g), openings: [], outer: false))
        }
        if hasServerRoom {
            let split = CGRect(x: server.minX, y: server.maxY, width: server.width, height: g)
            list.append(Wall(rect: split, openings: doors([serverDoor], in: split), outer: false))
        }
        walls = list
    }

    private mutating func placeDesks(_ ids: [String?], unit: String, office: String?, centerX: CGFloat, top: CGFloat) {
        let w = Self.workstation
        let left = centerX - w.width - Self.deskGap.width / 2
        for (i, id) in ids.enumerated() {
            let col = CGFloat(i % 2), row = CGFloat(i / 2)
            let origin = CGPoint(x: left + col * (w.width + Self.deskGap.width), y: top + row * (w.height + Self.deskGap.height))
            let rect = CGRect(origin: origin, size: w)
            if let id { deskIndex[id] = workstations.count }
            workstations.append(Workstation(agent: id, unit: unit, rect: rect,
                                            seat: CGPoint(x: origin.x + Self.seatOffset.x, y: origin.y + Self.seatOffset.y), office: office))
        }
    }

    // MARK: Places

    public func workstation(of agent: String) -> Workstation? { deskIndex[agent].map { workstations[$0] } }
    public func office(_ id: String?) -> Office? { offices.first { $0.unit.id == id } }
    public var coreRack: CGRect { racks.first { $0.kind == .core }?.rect ?? .zero }

    /// Where an agent goes for an activity (coffee, water, sofa, window, stretch, entrance).
    /// `slot` puts people side by side. nil when this floor has no such place for it.
    public func spot(_ name: String, for agent: String, slot: Int = 0) -> Spot? {
        guard let ws = workstation(of: agent) else { return nil }
        let side: CGFloat = slot == 0 ? 0 : (slot % 2 == 1 ? 1 : -1) * CGFloat((slot + 1) / 2) * 26
        switch name {
        case "coffee":
            return Spot(point: CGPoint(x: espresso.midX + side, y: espresso.midY + 30), pose: .coffee, facing: .down, inLobby: true)
        case "water":
            return Spot(point: CGPoint(x: cooler.midX - 6 + side, y: cooler.midY + 30), pose: .coffee, facing: .down, inLobby: true)
        case "sofa":
            return Spot(point: CGPoint(x: sofa.midX - 18 + CGFloat(slot % 2) * 36, y: sofa.midY - 8), pose: .sofa, facing: .down, inLobby: true)
        case "window":
            guard let room = office(ws.office), let w = room.windows.first else { return nil }
            let fromLeft = room.side == .left
            let y = min(max(ws.seat.y, room.rect.minY + wallReserve + 44), room.rect.maxY - 40) + side
            return Spot(point: CGPoint(x: w.midX + (fromLeft ? 34 : -34), y: y), pose: .stand,
                        facing: fromLeft ? .left : .right, inLobby: false)
        case "stretch":
            return Spot(point: CGPoint(x: ws.seat.x + 34, y: ws.seat.y + 18), pose: .stretch, facing: .up, inLobby: false)
        case "entrance":
            // Above the ground floor the way out is the stairs.
            if !hasServerRoom, let stairs {
                return Spot(point: CGPoint(x: stairs.maxX + 18, y: stairs.midY), pose: .walk, facing: .left, inLobby: true)
            }
            return Spot(point: CGPoint(x: entrance.midX, y: entrance.midY - 6), pose: .walk, facing: .down, inLobby: true)
        default:
            return nil
        }
    }

    /// Seat to spot, round the furniture (route): within the room, or for the lobby out through the
    /// office door, along the hallway and in through the lobby's side door. Where no way round is
    /// found, the plain way: up from the chair into the aisle and across.
    public func path(for agent: String, to spot: Spot) -> [CGPoint]? {
        guard let ws = workstation(of: agent) else { return nil }
        let seat = ws.seat
        let aisle = CGPoint(x: seat.x, y: seat.y + 40)
        guard spot.inLobby, let room = office(ws.office) else {
            return route(seat, spot.point, in: office(ws.office)?.rect ?? lobby)
                ?? [seat, aisle, CGPoint(x: spot.point.x, y: aisle.y), spot.point]
        }
        guard let hall = halls[room.side], let ld = lobbyDoors[room.side] else { return nil }
        let d = CGPoint(x: room.door.midX, y: room.door.midY)
        let l = CGPoint(x: ld.midX, y: ld.midY)
        let inward: CGFloat = room.side == .left ? -28 : 28
        let inside = CGPoint(x: l.x - inward, y: l.y)
        let doorway = CGPoint(x: d.x + inward, y: d.y)
        let out = route(seat, doorway, in: room.rect) ?? [seat, aisle, CGPoint(x: doorway.x, y: aisle.y), doorway]
        let across = route(inside, spot.point, in: lobby) ?? lobbyLegs(from: inside, to: spot.point)
        return out + [d, CGPoint(x: hall.midX, y: d.y), CGPoint(x: hall.midX, y: l.y), l] + across
    }

    /// The lobby furniture a walker goes around.
    private var lobbyObstacles: [CGRect] {
        ([sofa, coffeeTable] + cafeTables + workstations.filter { $0.office == nil }.map(\.rect) + [stairs ?? .zero]).filter { !$0.isEmpty }
    }

    /// From just inside a lobby door to a spot: across, then up or down to it; when that would cross
    /// the seating (the espresso bar is behind the sofa), up the side of the room and across instead.
    private func lobbyLegs(from a: CGPoint, to b: CGPoint) -> [CGPoint] {
        let direct = [a, CGPoint(x: b.x, y: a.y), b]
        guard crosses(direct, lobbyObstacles) else { return direct }
        let around = [a, CGPoint(x: a.x, y: b.y), b]
        return crosses(around, lobbyObstacles) ? direct : around
    }

    /// Whether an axis-aligned polyline runs through any of the rects. The furniture the walk ends
    /// at (the sofa, for a sit) does not count.
    private func crosses(_ pts: [CGPoint], _ rects: [CGRect]) -> Bool {
        guard let end = pts.last else { return false }
        let others = rects.filter { !$0.insetBy(dx: -6, dy: -6).contains(end) }
        for (p, q) in zip(pts, pts.dropFirst()) {
            let leg = CGRect(x: min(p.x, q.x), y: min(p.y, q.y), width: abs(q.x - p.x), height: abs(q.y - p.y)).insetBy(dx: -4, dy: -4)
            if others.contains(where: { leg.intersects($0) }) { return true }
        }
        return false
    }

    /// The robot's dock: in front of the core rack.
    public var dock: CGPoint { CGPoint(x: coreRack.midX, y: coreRack.maxY + 26) }

    /// From a place to the lobby hub: "dock", or the spot beside an agent's chair.
    public func toHub(_ node: String) -> [CGPoint]? {
        let sd = CGPoint(x: serverDoor.midX, y: serverDoor.midY)
        let hub = CGPoint(x: sd.x, y: lobby.minY + 96)
        if node == "dock" {
            return [dock, CGPoint(x: sd.x, y: sd.y - 26), sd, CGPoint(x: sd.x, y: sd.y + 26), hub]
        }
        guard let ws = workstation(of: node) else { return nil }
        let spot = CGPoint(x: ws.seat.x + Self.robotBeside.x, y: ws.seat.y + Self.robotBeside.y)
        guard let room = office(ws.office) else { return route(spot, hub, in: lobby) ?? [spot, hub] }
        guard let hall = halls[room.side], let ld = lobbyDoors[room.side] else { return nil }
        let d = CGPoint(x: room.door.midX, y: room.door.midY)
        let l = CGPoint(x: ld.midX, y: ld.midY)
        let inward: CGFloat = room.side == .left ? -28 : 28
        let aisle = ws.seat.y + 40
        let doorway = CGPoint(x: d.x + inward, y: d.y), inside = CGPoint(x: l.x - inward, y: l.y)
        let out = route(spot, doorway, in: room.rect) ?? [spot, CGPoint(x: spot.x, y: aisle), CGPoint(x: doorway.x, y: aisle), doorway]
        let across = route(inside, hub, in: lobby) ?? [inside, CGPoint(x: inside.x, y: hub.y), hub]
        return out + [d, CGPoint(x: hall.midX, y: d.y), CGPoint(x: hall.midX, y: l.y), l] + across
    }

    /// From one place to another through the lobby hub.
    public func robotRoute(from: String, to: String) -> [CGPoint]? {
        guard let a = toHub(from), let b = toHub(to) else { return nil }
        return a + b.reversed().dropFirst()
    }
}

public enum Pose: String, Sendable {
    case sitIdle, sitType, sitRelax, walk, coffee, stretch, stand, sofa

    public var seated: Bool { self == .sitIdle || self == .sitType || self == .sitRelax }
}

public enum Facing: String, Sendable {
    case up, down, left, right

    /// The way a segment from a to b goes.
    public static func along(_ a: CGPoint, _ b: CGPoint) -> Facing {
        let dx = b.x - a.x, dy = b.y - a.y
        return abs(dx) > abs(dy) ? (dx > 0 ? .right : .left) : (dy > 0 ? .down : .up)
    }
}

/// Polylines: lengths and points along them.
public enum Polyline {
    public static func length(_ pts: [CGPoint]) -> CGFloat {
        zip(pts, pts.dropFirst()).reduce(0) { $0 + hypot($1.1.x - $1.0.x, $1.1.y - $1.0.y) }
    }

    /// The point at fraction f of the length, and the index of the segment it is on (1-based end).
    public static func point(_ pts: [CGPoint], at f: Double) -> (point: CGPoint, segment: Int) {
        guard pts.count > 1 else { return (pts.first ?? .zero, 0) }
        var d = CGFloat(max(0, min(1, f))) * length(pts)
        for i in 1..<pts.count {
            let a = pts[i - 1], b = pts[i]
            let seg = hypot(b.x - a.x, b.y - a.y)
            if d <= seg {
                let t = seg > 0 ? d / seg : 1
                return (CGPoint(x: a.x + (b.x - a.x) * t, y: a.y + (b.y - a.y) * t), i)
            }
            d -= seg
        }
        return (pts[pts.count - 1], pts.count - 1)
    }

    /// The rest of a path from fraction f on: the point there, then the later corners.
    public static func rest(_ pts: [CGPoint], from f: Double) -> [CGPoint] {
        let (p, i) = point(pts, at: f)
        return [p] + pts.dropFirst(max(i, 1))
    }

    /// The facing on the segment the point at fraction f lies on.
    public static func facing(_ pts: [CGPoint], at f: Double) -> Facing {
        let (_, i) = point(pts, at: f)
        guard i >= 1, i < pts.count else { return .down }
        var j = i
        while j < pts.count, hypot(pts[j].x - pts[j - 1].x, pts[j].y - pts[j - 1].y) < 1 { j += 1 }
        return j < pts.count ? Facing.along(pts[j - 1], pts[j]) : .down
    }
}
