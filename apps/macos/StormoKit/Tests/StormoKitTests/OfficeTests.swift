import CoreGraphics
import Foundation
import Testing

@testable import StormoKit

private func demo() throws -> (Fleet, OfficeLook) {
    let fleet = try JSONDecoder().decode(Fleet.self, from: fixture("api_fleet"))
    let look = OfficeLook(instance: try JSONDecoder().decode(InstanceLook.self, from: fixture("api_instance")))
    return (fleet, look)
}

private func agent(_ id: String, unit: String = "sales", state: String = "running", office: OfficeState? = nil) -> FleetAgent {
    FleetAgent(id: id, name: id.capitalized, unit: unit, state: state, office: office)
}

@Suite struct Look {
    @Test func hashAndPicksMatchTheWebOffice() throws {
        // Reference values from app.js's hash (FNV-1a) and picks.
        #expect(OfficeLook.hash("atlas") == 3_407_328_204)
        #expect(OfficeLook.hash("scout") == 3_273_829_637)
        let bare = OfficeLook(instance: nil)
        #expect(bare.hue(unit: "sales") == "#e879f9" && bare.wall(unit: "sales") == "shelves" && bare.floor(unit: "sales") == "library")
        #expect(bare.hue(unit: "group") == OfficePalette.groupHue)
        let s = bare.sprite(for: agent("scout"))
        #expect(s.skin == "#8d5a3b" && s.hair == "#1f1a17" && s.hairStyle == "fade" && s.shirt == "#e879f9")
    }

    @Test func instanceLookWins() throws {
        let (fleet, look) = try demo()
        #expect(look.hue(unit: "sales") == "#2dd4bf" && look.floor(unit: "product") == "concrete" && look.wall(unit: "research") == "shelves")
        let byte = try #require(fleet.agents.first { $0.id == "byte" })
        // Two screens, no app of its own: the unit's app on both.
        #expect(look.desk(for: byte) == ResolvedDesk(app: "design", apps: ["design", "design"], props: ["laptop", "duck", "notes", "mug"], side: "whiteboard"))
        #expect(look.sprite(for: byte).hairStyle == "bald" && look.sprite(for: byte).accessory == "cap")
        #expect(look.shortName("Acme Sales") == "Sales" && look.shortName("Commons") == "Commons")
    }

    @Test func moodsStyleARoomUnderItsOwnChoices() throws {
        let unit = { (mood: String?, floor: String?, decor: [String]?) in
            InstanceLook.Unit(hue: "#123456", wall: nil, floor: floor, desk: nil, mood: mood, decor: decor, frames: ["a.png", "b.jpg"])
        }
        var inst = InstanceLook(name: "A", org: "A", slug: "a", clocks: [], units: ["lab": unit("creative", nil, nil), "den": unit("library", "wood", ["sofa", "unicorn"])])
        let look = OfficeLook(instance: inst)
        #expect(look.floor(unit: "lab") == "concrete" && look.wall(unit: "lab") == "moodboard" && look.accent(unit: "lab") == "#b5523a")
        #expect(look.decor(unit: "lab") == ["rug", "armchair", "plants", "side-table"] && look.frameCount(unit: "lab") == 2)
        // What the unit sets wins over its mood; unknown decor is dropped.
        #expect(look.floor(unit: "den") == "wood" && look.wall(unit: "den") == "shelves" && look.decor(unit: "den") == ["sofa"])
        // No mood, no decor: a plant, as every room had; the accent is the unit's hue.
        inst.units["lab"] = unit(nil, nil, nil)
        #expect(OfficeLook(instance: inst).decor(unit: "lab") == ["plant"] && OfficeLook(instance: inst).accent(unit: "lab") == "#123456")
    }

    /// /api/instance as the core sends it: no decor is the mood's, an empty list is none.
    @Test func anEmptyDecorListIsNoDecorAndNullIsTheMoods() throws {
        let json = ##"{"name":"A","org":"A","slug":"a","clocks":[],"units":{"bare":{"hue":"#123456","mood":"social","decor":[]},"plain":{"hue":"#123456","mood":"social"}}}"##
        let look = OfficeLook(instance: try JSONDecoder().decode(InstanceLook.self, from: Data(json.utf8)))
        #expect(look.decor(unit: "bare") == [])
        #expect(look.decor(unit: "plain") == ["sofa", "coffee-table", "rug", "plant"])
    }

    @Test func floorsKeepTheRosterAndSeatTheRestOnTheGround() throws {
        let (_, look) = try demo()
        // A core without office.floors (or none set): one floor with every unit.
        #expect(look.floors(units: ["sales", "research", "product"]) == [["sales", "research", "product"]])
        // Configured: ground floor first; unknown ids and repeats dropped; the unplaced on the ground.
        let floors = look.floors(units: ["sales", "research", "product", "ops"],
                                 configured: [["research", "ghost"], ["sales", "research"], ["nobody"]])
        #expect(floors == [["research", "product", "ops"], ["sales"]])
        // Nothing configured is present: one floor again.
        #expect(look.floors(units: ["sales"], configured: [["ghost"]]) == [["sales"]])
        // Decoded from /api/instance: `floors` absent from an older core is nil.
        let decoded = try JSONDecoder().decode(InstanceLook.self, from: Data(#"{"name":"A","org":"A","slug":"a","clocks":[],"units":{},"floors":[["x"],["y"]]}"#.utf8))
        #expect(decoded.floors == [["x"], ["y"]])
    }

    @Test func modesAndWords() {
        var a = agent("atlas", office: OfficeState(activity: "desk", phase: "seated", start: 0, end: nil, from: nil, slot: 0, label: "", working: true, seq: 1))
        a.activity = Activity(activeAgents: 1, gatewayBusy: false, source: "slack")
        #expect(OfficeLook.mode(of: a) == .busy && OfficeLook.statusText(a, serverNow: 0) == "Working · Slack")
        a.office?.working = false
        a.office?.label = "getting coffee"
        a.activity?.lastActive = "2026-10-09T04:00:00Z"
        let now = OfficeLook.epochMillis("2026-10-09T04:12:00Z")!
        #expect(OfficeLook.statusText(a, serverNow: now) == "Idle 12m · getting coffee")
        a.health = "unhealthy"
        #expect(OfficeLook.mode(of: a) == .alert)
        // Stopped on purpose is off shift; a container that is there and not running asks for a look.
        #expect(OfficeLook.mode(of: agent("x", state: "stopped")) == .away)
        let gone = agent("x", state: "exited")
        #expect(OfficeLook.mode(of: gone) == .down && gone.needsAttention && OfficeLook.statusText(gone, serverNow: 0) == "Exited")
        #expect(!OfficeMode.down.present)
        #expect(OfficeLook.sourceLabel("api_server") == "API run" && OfficeLook.sourceLabel("my_bot") == "my bot")
    }

    /// The counts are the modes: nobody is in two of working, idle and attention.
    @Test func summaryCountsEachAgentOnce() throws {
        let working = OfficeState(activity: "desk", phase: "seated", start: 0, end: nil, from: nil, slot: 0, label: "", working: true, seq: 1)
        var alerting = agent("sage", office: working)
        alerting.detail = "nap sidecar exited"
        var idle = agent("byte", office: working)
        idle.office?.working = false
        idle.pendingLearnings = 3
        var busy = agent("echo", office: working)
        busy.pendingSkills = 1
        let fleet = [alerting, idle, busy, agent("nova", state: "stopped"), agent("scout", state: "exited")]
        var f = try JSONDecoder().decode(Fleet.self, from: fixture("api_fleet"))
        f.agents = fleet
        let s = FleetSummary(f)
        #expect(s.total == 5 && s.onShift == 3 && s.working == 1 && s.idle == 1 && s.attention == 2)
        #expect(s.working + s.idle + s.attention + 1 == s.total)
        #expect(s.toReview == 2 && s.reviewItems == 4)
    }
}

@Suite struct Camera {
    @Test func zoomNeverLeavesWhatTheCameraShows() {
        var c = OfficeCamera(fit: 1)
        #expect(c.scale == 1 && c.maxZoom == 1.6)
        for _ in 0..<10 { c.setZoom(c.zoom * 1.25) }
        #expect(c.zoom == 1.6 && abs(c.scale - OfficeCamera.closest) < 1e-9)
        // One step out moves the camera at once: nothing was spent past the limit.
        c.setZoom(c.zoom / 1.25)
        #expect(c.scale > OfficeCamera.closest)
        for _ in 0..<10 { c.setZoom(c.zoom / 1.25) }
        #expect(c.zoom == 1 && !c.isZoomed)
        // A view too large for the floor: a margin, and no zoom to offer.
        let big = OfficeCamera(fit: 0.5, zoom: 3)
        #expect(big.scale == 0.6 && big.maxZoom == 1 && big.zoom == 1)
    }

    @Test func detailFollowsTheDistance() {
        #expect(OfficeDetail(cameraScale: 0.7) == .near && OfficeDetail(cameraScale: 1.4) == .mid && OfficeDetail(cameraScale: 2.4) == .far)
        #expect(OfficeDetail.labelScale(cameraScale: 0.7) == 1)
        // Out at 2 floor points per view point a label still shows at 0.9 of its size.
        #expect(abs(OfficeDetail.labelScale(cameraScale: 2) / 2 - 0.9) < 1e-9)
    }

    @Test func roomsCountTheirPeopleOnce() {
        let working = OfficeState(activity: "desk", phase: "seated", start: 0, end: nil, from: nil, slot: 0, label: "", working: true, seq: 1)
        var idle = agent("byte", office: working)
        idle.office?.working = false
        idle.pendingLearnings = 2
        let s = RoomSummary([agent("echo", office: working), idle, agent("nova", state: "stopped"), agent("scout", state: "exited")])
        #expect(s.total == 4 && s.working == 1 && s.idle == 1 && s.attention == 1 && s.offShift == 1 && s.toReview == 2)
        #expect(s.words == "1 working, 1 idle, 1 needs attention, 1 off shift, 2 to review")
        #expect(RoomSummary([]).words == "nobody here")
    }
}

@Suite struct Timeline {
    @Test func decodesAndAddsUpTheWork() throws {
        let json = #"{"now":7200000,"from":0,"gapMs":120000,"agents":{"atlas":[{"start":600000,"end":1320000,"events":9},{"start":3600000,"end":3600000,"events":1}]}}"#
        let t = try JSONDecoder().decode(FleetTimeline.self, from: Data(json.utf8))
        #expect(t.agents["atlas"]?.count == 2 && t.agents["nova"] == nil)
        // 12 minutes, and a lone event counted as half a minute.
        #expect(t.worked("atlas") == 750_000 && t.worked("nova") == 0)
        #expect(FleetTimeline.duration(750_000) == "13m" && FleetTimeline.duration(0) == "" && FleetTimeline.duration(20_000) == "under a minute")
        #expect(FleetTimeline.duration(72 * 60_000) == "1h 12m" && FleetTimeline.duration(120 * 60_000) == "2h")
    }

    @Test func axisPlacesMomentsAndRoundMarks() {
        let hour: Int64 = 3_600_000
        let axis = TimelineAxis(from: 10 * hour + 20 * 60_000, to: 16 * hour + 20 * 60_000, width: 600)
        #expect(axis.x(axis.from) == 0 && axis.x(axis.to) == 600 && axis.x(13 * hour + 20 * 60_000) == 300)
        #expect(axis.x(0) == 0 && axis.x(99 * hour) == 600)
        #expect(axis.time(at: 300) == 13 * hour + 20 * 60_000)
        // Six hours over 600 points: a mark an hour, on the hour.
        let utc = TimeZone(identifier: "UTC")!
        #expect(axis.marks(zone: utc) == (11...16).map { Int64($0) * hour })
        // Half-hour zones round on their own clock.
        let kolkata = TimeZone(identifier: "Asia/Kolkata")!
        #expect(axis.marks(zone: kolkata).allSatisfy { ($0 + 19_800_000) % hour == 0 })
        // A week: a mark a day.
        let week = TimelineAxis(from: 0, to: 7 * 24 * hour, width: 600)
        #expect(week.marks(zone: utc) == (1...6).map { Int64($0) * 24 * hour })
        // A lone event is still a bar, inside the lane.
        let lone = axis.bar(.init(start: axis.to, end: axis.to, events: 1))
        #expect(lone.width == 2 && lone.x == 598)
        let spans = [FleetTimeline.Span(start: 11 * hour, end: 11 * hour + 60_000, events: 3)]
        #expect(axis.span(at: 11 * hour - 30_000, in: spans, slop: 60_000) == spans[0] && axis.span(at: 12 * hour, in: spans, slop: 60_000) == nil)
    }
}

@Suite struct Floor {
    private func checkZoneGeometry(_ plan: FloorPlan) throws {
        for zone in plan.zones {
            let room = try #require(plan.office(zone.unit))
            #expect(zone.rect.minX > room.rect.minX && zone.rect.maxX < room.rect.maxX)
            #expect(zone.rect.minY > room.rect.minY && zone.rect.maxY < room.rect.maxY)
            #expect(plan.workstations.allSatisfy { !zone.rect.intersects($0.rect) })
        }
    }

    @Test func aUnitHeadGetsAnOfficeOfTheirOwn() throws {
        let (fleet, base) = try demo()
        var inst = try #require(base.instance)
        let lead = try #require(fleet.agents.first { $0.unit == "sales" })
        inst.units["sales"]?.head = lead.id
        let look = OfficeLook(instance: inst)
        let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, clocks: ["Lisbon"])
        // the head's office is the room after the unit's: across the hall, on its row, in its look,
        // holding only the head
        #expect(plan.offices.map(\.unit.id) == ["product", "sales", "support", "research", "sales~head"])
        let room = try #require(plan.office("sales~head"))
        let unitRoom = try #require(plan.office("sales"))
        #expect(room.side != unitRoom.side && room.row == unitRoom.row)
        #expect(room.unit.name == "Head of Sales" && room.hue == look.hue(unit: "sales") && room.floor == look.floor(unit: "sales"))
        let ws = try #require(plan.workstation(of: lead.id))
        #expect(ws.office == "sales~head" && room.rect.contains(ws.rect))
        #expect(plan.workstations.filter { $0.office == "sales~head" }.count == 1)
        #expect(!plan.workstations.contains { $0.office == "sales" && $0.agent == lead.id })
        let coffee = try #require(plan.spot("coffee", for: lead.id))
        let route = try #require(plan.path(for: lead.id, to: coffee))
        #expect(route.first == ws.seat)
        // a head who is not in the unit is ignored
        inst.units["sales"]?.head = "nobody"
        let plain = FloorPlan(units: fleet.units, agents: fleet.agents, look: OfficeLook(instance: inst))
        #expect(plain.office("sales~head") == nil)
    }

    @Test func storeysStackWithStairsAndOneServerRoom() throws {
        let (fleet, look) = try demo()
        // two storeys: the first two units and the lobby's people below, the rest above
        let below = Set(["group"] + fleet.units.filter { $0.id != "group" }.prefix(2).map(\.id))
        let parts = [fleet.units.filter { below.contains($0.id) }, fleet.units.filter { !below.contains($0.id) }]
        func plans(_ fp: FloorPlan.Footprint?) -> [FloorPlan] {
            parts.enumerated().map { i, units in
                let ids = Set(units.map(\.id))
                return FloorPlan(units: units, agents: fleet.agents.filter { ids.contains($0.unit) }, look: look, clocks: i == 0 ? ["Lisbon"] : [],
                                 fitting: 1.8, storey: .init(index: i, count: 2), footprint: fp)
            }
        }
        let first = plans(nil)
        let fp = first.dropFirst().reduce(first[0].footprint) { $0.union($1.footprint) }
        let stack = plans(fp)
        // one outline, so the stairs stand over each other
        #expect(stack[0].size == stack[1].size && stack[0].lobby.minX == stack[1].lobby.minX)
        let up = try #require(stack[0].stairs), down = try #require(stack[1].stairs)
        #expect(up == down)
        // the server room, its racks and the way out only on the ground floor
        #expect(stack[0].hasServerRoom && !stack[0].racks.isEmpty && stack[0].server.height > 0)
        #expect(!stack[1].hasServerRoom && stack[1].racks.isEmpty && stack[1].lobby.minY == stack[0].server.minY)
        #expect(stack[1].walls.allSatisfy { !$0.outer || $0.openings.isEmpty })
        for plan in stack {
            let s = try #require(plan.stairs)
            #expect(plan.lobby.insetBy(dx: 8, dy: 8).contains(s))
            let furniture = [plan.sofa, plan.coffeeTable, plan.reception, plan.counter, plan.fridge, plan.cooler] + plan.cafeTables
                + plan.workstations.map(\.rect) + plan.clocks
            #expect(!furniture.contains { !$0.isEmpty && $0.intersects(s) })
            #expect(plan.lobbyDoors.values.allSatisfy { $0.maxY < s.minY })
        }
        // above the ground floor, leaving is taking the stairs
        let upstairs = try #require(fleet.agents.first { !below.contains($0.unit) })
        let out = try #require(stack[1].spot("entrance", for: upstairs.id))
        #expect(out.point.x > down.maxX && abs(out.point.y - down.midY) < 1)
        #expect(stack[1].path(for: upstairs.id, to: out) != nil)
        // a building of one is unchanged
        let one = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, storey: .init(index: 0, count: 1))
        #expect(one.stairs == nil && one.storey == nil && one.hasServerRoom)
    }

    @Test func everyDeskIsInItsOfficeAndRoutesConnect() throws {
        let (fleet, look) = try demo()
        let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, clocks: ["Lisbon", "New York"])
        #expect(plan.offices.map(\.unit.id) == ["product", "sales", "research", "support"])
        #expect(plan.offices.filter { $0.side == .left }.map(\.unit.id) == ["product", "sales"])
        for a in fleet.agents {
            let ws = try #require(plan.workstation(of: a.id), "\(a.id)")
            let room = try #require(plan.office(ws.office))
            #expect(room.rect.contains(ws.rect), "\(a.id)")
            #expect(room.unit.id == a.unit)
            for trip in ["coffee", "water", "sofa", "window", "stretch"] {
                let spot = try #require(plan.spot(trip, for: a.id), "\(a.id) \(trip)")
                let path = try #require(plan.path(for: a.id, to: spot))
                #expect(path.first == ws.seat && path.last == spot.point)
                // Corners only: every leg is horizontal or vertical.
                for (p, q) in zip(path, path.dropFirst()) { #expect(p.x == q.x || p.y == q.y, "\(a.id) \(trip)") }
            }
            let route = try #require(plan.robotRoute(from: "dock", to: a.id))
            #expect(route.first == plan.dock)
            #expect(route.last == CGPoint(x: ws.seat.x + FloorPlan.robotBeside.x, y: ws.seat.y + FloorPlan.robotBeside.y))
        }
        for o in plan.offices {
            let desks = plan.workstations.filter { $0.office == o.unit.id }
            let count = fleet.agents.filter { $0.unit == o.unit.id }.count
            #expect(desks.count == max(1, count))
            #expect(desks.filter { $0.agent == nil }.count == (count == 0 ? 1 : 0))
        }
        try checkZoneGeometry(plan)
        #expect(plan.lobby.minY > plan.server.maxY && plan.racks.count == 4 && plan.clocks.count == 2)
        #expect(plan.size.width == 1400)
        // Two short clocks fit beside the lobby sign; four long ones get their own row, kitchen below.
        #expect(plan.clocks.allSatisfy { $0.minY < plan.lobby.minY + 10 })
        let crowded = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, clocks: ["San Francisco", "New York", "Lisbon", "Singapore"])
        #expect(crowded.clocks.allSatisfy { $0.minY > crowded.lobby.minY + 30 && crowded.lobby.contains($0) })
        #expect(crowded.fridge.minY >= crowded.clocks[0].maxY)
        #expect(crowded.clocks[0].width > 56)
    }

    @Test func takesTheViewsShape() throws {
        let (fleet, look) = try demo()
        for aspect in [0.8, 1.2, 1.77, 2.6] as [CGFloat] {
            let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, clocks: ["Lisbon"], fitting: aspect)
            #expect(abs(plan.size.width / plan.size.height - aspect) < 0.01, "\(aspect)")
            for ws in plan.workstations where ws.office != nil {
                #expect(plan.office(ws.office)!.rect.contains(ws.rect), "\(aspect)")
            }
            for a in fleet.agents { #expect(plan.path(for: a.id, to: plan.spot("coffee", for: a.id)!) != nil) }
            #expect(abs(plan.lobby.maxY + 8 - plan.size.height) < 0.001)
        }
        // Past the limits it keeps a sane shape.
        let narrow = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, fitting: 0.2)
        #expect(abs(narrow.size.width / narrow.size.height - FloorPlan.aspectRange.lowerBound) < 0.01)
    }

    @Test func lobbyWalksGoAroundTheSeating() throws {
        let (fleet, look) = try demo()
        for aspect in [nil, 1.2, 1.8] as [CGFloat?] {
            let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, clocks: ["Lisbon"], fitting: aspect)
            let seating = [plan.sofa, plan.coffeeTable] + plan.cafeTables
            for a in fleet.agents {
                for trip in ["coffee", "water"] {
                    let spot = try #require(plan.spot(trip, for: a.id))
                    let path = try #require(plan.path(for: a.id, to: spot))
                    for (p, q) in zip(path, path.dropFirst()) {
                        let leg = CGRect(x: min(p.x, q.x), y: min(p.y, q.y), width: abs(q.x - p.x), height: abs(q.y - p.y))
                        #expect(!seating.contains { $0.intersects(leg) }, "\(a.id) \(trip) \(String(describing: aspect))")
                        #expect(p.x == q.x || p.y == q.y)
                    }
                }
                // A walk to the sofa still ends on it.
                let sit = try #require(plan.spot("sofa", for: a.id))
                #expect(plan.path(for: a.id, to: sit)?.last == sit.point)
            }
        }
    }

    /// Walks go round what a view says stands on the floor (Studio 3D's measured furniture), keep a
    /// body's width off it and stay in their room, in straight legs.
    @Test func walksGoRoundTheFurnitureAViewMeasured() throws {
        let (fleet, look) = try demo()
        var plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, clocks: ["Lisbon"])
        for a in fleet.agents {
            let ws = try #require(plan.workstation(of: a.id))
            let room = try #require(plan.office(ws.office))
            // A cabinet right behind the chair, across the way to the door.
            let cabinet = CGRect(x: ws.seat.x - 60, y: ws.seat.y + 30, width: 120, height: 40).intersection(room.rect.insetBy(dx: 12, dy: 12))
            plan.obstacles = [cabinet]
            for trip in ["coffee", "window"] {
                let spot = try #require(plan.spot(trip, for: a.id))
                let path = try #require(plan.path(for: a.id, to: spot))
                #expect(path.first == ws.seat && path.last == spot.point)
                for (p, q) in zip(path, path.dropFirst()) {
                    #expect(p.x == q.x || p.y == q.y, "\(a.id) \(trip)")
                    let leg = CGRect(x: min(p.x, q.x), y: min(p.y, q.y), width: abs(q.x - p.x), height: abs(q.y - p.y))
                    #expect(!leg.intersects(cabinet.insetBy(dx: -8, dy: -8)), "\(a.id) \(trip): \(path)")
                }
            }
        }
    }

    @Test func wallsEncloseEveryRoomAndCutEveryDoor() throws {
        let (fleet, look) = try demo()
        for aspect in [nil, 1.2, 1.8, 2.6] as [CGFloat?] {
            let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, clocks: ["Lisbon"], fitting: aspect)
            let spaces = plan.offices.map(\.rect) + [plan.server, plan.lobby] + plan.halls.values
            // No wall stands in a room or hall.
            for wall in plan.walls {
                for r in spaces { #expect(wall.rect.intersection(r).isEmpty || wall.rect.intersection(r).width * wall.rect.intersection(r).height < 0.01) }
                for o in wall.openings { #expect(wall.rect.insetBy(dx: -0.01, dy: -0.01).contains(o)) }
            }
            // Every door is a doorway in exactly one wall.
            let doors = plan.offices.map(\.door) + Array(plan.lobbyDoors.values) + [plan.serverDoor, plan.entrance]
            for d in doors {
                #expect(plan.walls.filter { $0.openings.contains { $0.intersects(d.insetBy(dx: 0.5, dy: 0.5)) } }.count == 1, "\(d)")
            }
            // Just outside every edge of every room and hall there is wall or a doorway, every 8 pt.
            func covered(_ p: CGPoint) -> Bool {
                plan.walls.contains { $0.rect.insetBy(dx: -0.5, dy: -0.5).contains(p) }
            }
            for r in spaces {
                for x in stride(from: r.minX + 1, to: r.maxX - 1, by: 8) {
                    #expect(covered(CGPoint(x: x, y: r.minY - 2)) && covered(CGPoint(x: x, y: r.maxY + 2)), "\(r) x \(x)")
                }
                for y in stride(from: r.minY + 1, to: r.maxY - 1, by: 8) {
                    #expect(covered(CGPoint(x: r.minX - 2, y: y)) && covered(CGPoint(x: r.maxX + 2, y: y)), "\(r) y \(y)")
                }
            }
            #expect(plan.walls.filter(\.outer).count == 4)
        }
    }

    @Test func styleShapesAndWallReserve() throws {
        let (fleet, look) = try demo()
        let shapes: ClosedRange<CGFloat> = 1.6...2.4
        let squat = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, fitting: 1.2, shapes: shapes, wallReserve: 92)
        #expect(abs(squat.size.width / squat.size.height - shapes.lowerBound) < 0.01)
        #expect(squat.wallReserve == 92)
        for ws in squat.workstations where ws.office != nil {
            let room = try #require(squat.office(ws.office))
            #expect(ws.rect.minY >= room.rect.minY + 92, "\(ws.id)")
            #expect(room.rect.contains(ws.rect))
        }
        for zone in squat.zones where zone.id.hasSuffix("-upper") {
            #expect(zone.rect.minY >= squat.office(zone.unit)!.rect.minY + 92)
        }
        try checkZoneGeometry(squat)
        // The default keeps the old shape and wall.
        let plain = FloorPlan(units: fleet.units, agents: fleet.agents, look: look)
        #expect(plain.wallReserve == FloorPlan.wallFaceHeight)
        // Racks at the back wall: all below the wall, on one floor line, the dock in front of them.
        let back = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, wallReserve: 92, racksAtBackWall: true)
        #expect(back.racks.allSatisfy { $0.rect.minY >= back.server.minY + 92 && back.server.contains($0.rect) })
        #expect(Set(back.racks.map(\.rect.maxY)).count == 1)
        #expect(abs(back.racks.map(\.rect.minY).min()! - (back.server.minY + 92 + 12)) < 0.01,
                "\(back.racks.map(\.rect)) \(back.server) / \(plain.racks.map(\.rect)) \(plain.server)")
        #expect(back.server.contains(back.dock) && back.dock.y > back.coreRack.maxY)
    }

    @Test func lobbyAgentsAndOddUnits() throws {
        let units = [FleetUnit(id: "group", name: "G"), FleetUnit(id: "a", name: "A"), FleetUnit(id: "b", name: "B"), FleetUnit(id: "c", name: "C")]
        let agents = [agent("core", unit: "group"), agent("x", unit: "a")] + (1...7).map { agent("c\($0)", unit: "c") }
        let plan = FloorPlan(units: units, agents: agents, look: OfficeLook(instance: nil))
        // a and c on the left, b on the right running down both rows.
        #expect(plan.office("b")?.span == 2)
        let emptyRoomDesks = plan.workstations.filter { $0.office == "b" }
        #expect(emptyRoomDesks.count == 1 && emptyRoomDesks.first?.agent == nil)
        #expect(plan.workstations.filter { $0.office == "c" }.count == 7)
        #expect(Set(plan.zones.map(\.id)) == ["zone-a-side", "zone-b-upper"])
        try checkZoneGeometry(plan)
        #expect(plan.lobby.contains(plan.workstation(of: "core")!.rect))
        #expect(plan.spot("window", for: "core") == nil)
        #expect(plan.office("c")!.rect.contains(plan.workstation(of: "c7")!.rect))
    }

    @Test func polyline() {
        let pts = [CGPoint(x: 0, y: 0), CGPoint(x: 10, y: 0), CGPoint(x: 10, y: 10)]
        #expect(Polyline.length(pts) == 20)
        #expect(Polyline.point(pts, at: 0.75).point == CGPoint(x: 10, y: 5))
        #expect(Polyline.facing(pts, at: 0.25) == .right && Polyline.facing(pts, at: 0.75) == .down)
        #expect(Polyline.rest(pts, from: 0.25) == [CGPoint(x: 5, y: 0), CGPoint(x: 10, y: 0), CGPoint(x: 10, y: 10)])
    }
}

@Suite struct Play {
    func office(_ activity: String, _ phase: String, start: Int64, end: Int64?, seq: Int, working: Bool = false) -> OfficeState {
        OfficeState(activity: activity, phase: phase, start: start, end: end, from: nil, slot: 0, label: "", working: working, seq: seq)
    }

    @Test func joinsMidWalkThenHoldsTheSpotThenTurnsBack() throws {
        let (fleet, look) = try demo()
        let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look)
        let seat = plan.workstation(of: "atlas")!.seat
        let spot = plan.spot("coffee", for: "atlas")!
        let playback = OfficePlayback()
        var atlas = fleet.agents.first { $0.id == "atlas" }!

        atlas.office = office("coffee", "going", start: 0, end: 10_000, seq: 5)
        let mid = try #require(playback.frame(for: atlas, plan: plan, now: 5_000))
        #expect(mid.walking && mid.pose == .walk && mid.point != seat && mid.point != spot.point)
        let there = try #require(playback.frame(for: atlas, plan: plan, now: 10_001))
        #expect(!there.walking && there.point == spot.point && there.pose == .coffee)

        // Work arrives while walking out again: the walk back starts where the person is.
        atlas.office = office("coffee", "going", start: 20_000, end: 30_000, seq: 6)
        let out = try #require(playback.frame(for: atlas, plan: plan, now: 25_000))
        atlas.office = office("coffee", "returning", start: 25_000, end: 27_000, seq: 7, working: true)
        let back = try #require(playback.frame(for: atlas, plan: plan, now: 25_000))
        #expect(back.walking && abs(back.point.x - out.point.x) < 1 && abs(back.point.y - out.point.y) < 1)
        let home = try #require(playback.frame(for: atlas, plan: plan, now: 27_001))
        #expect(home.point == seat && home.pose == .sitType && !home.away)
        #expect(playback.trail(for: "atlas", now: 27_001) == nil)
    }

    @Test func trailFollowsTheRouteFromTheSeat() throws {
        let (fleet, look) = try demo()
        let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look)
        let seat = plan.workstation(of: "atlas")!.seat
        let spot = plan.spot("coffee", for: "atlas")!
        let route = try #require(plan.path(for: "atlas", to: spot))
        let playback = OfficePlayback()
        var atlas = fleet.agents.first { $0.id == "atlas" }!
        atlas.office = office("coffee", "going", start: 0, end: 10_000, seq: 1)
        let mid = try #require(playback.frame(for: atlas, plan: plan, now: 5_000))
        let out = try #require(playback.trail(for: "atlas", now: 5_000))
        #expect(out.first == seat && out.last == mid.point && out.count >= 2)
        // Every corner it passes is one of the route's own (it never cuts across).
        #expect(out.dropLast().allSatisfy { route.contains($0) })
        _ = playback.frame(for: atlas, plan: plan, now: 10_001)
        #expect(playback.trail(for: "atlas", now: 10_001) == route)
        atlas.office = office("coffee", "returning", start: 20_000, end: 30_000, seq: 2)
        let back = try #require(playback.frame(for: atlas, plan: plan, now: 25_000))
        let left = try #require(playback.trail(for: "atlas", now: 25_000))
        #expect(left.first == back.point && left.last == seat)
    }

    @Test func awayAndReduceMotion() throws {
        let (fleet, look) = try demo()
        let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look)
        let playback = OfficePlayback()
        playback.reduceMotion = true
        var scout = fleet.agents.first { $0.id == "scout" }!
        scout.office = office("arrive", "going", start: 0, end: 10_000, seq: 1)
        let f = try #require(playback.frame(for: scout, plan: plan, now: 1_000))
        #expect(!f.walking && f.point == plan.workstation(of: "scout")!.seat)
        scout.office = office("away", "seated", start: 0, end: nil, seq: 2)
        #expect(try #require(playback.frame(for: scout, plan: plan, now: 2_000)).away)
    }

    @Test func robotRollsThroughTheHub() throws {
        let (fleet, look) = try demo()
        let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look)
        let playback = OfficePlayback()
        let going = RobotState(phase: "going", from: "dock", target: "atlas", start: 0, end: 7_000, seq: 1)
        let mid = playback.robotFrame(going, plan: plan, now: 3_500)
        #expect(mid.rolling && !mid.writing)
        let there = playback.robotFrame(RobotState(phase: "there", from: "dock", target: "atlas", seq: 2), plan: plan, now: 8_000)
        #expect(there.writing && there.point == plan.toHub("atlas")!.first)
        #expect(playback.robotFrame(RobotState(phase: "docked", seq: 3), plan: plan, now: 9_000).point == plan.dock)
    }
}

@Suite struct Paths {
    @Test func parsesCompactRelativeData() {
        #expect(SVGPath.tokenize("l2.4-3.4") == [.command("l"), .number(2.4), .number(-3.4)])
        #expect(SVGPath.tokenize("M23 18.4h4M1.5.5") == [.command("M"), .number(23), .number(18.4), .command("h"), .number(4), .command("M"), .number(1.5), .number(0.5)])
        let box = SVGPath.parse("M19.1 15H20.9").boundingBox
        #expect(abs(box.minX - 19.1) < 0.001 && abs(box.maxX - 20.9) < 0.001)
        let hair = SVGPath.parse("M11 13.5Q10.5 4 20 4Q29.5 4 29 13.5Q26.5 8.5 20 8.8Q13.5 8.5 11 13.5Z")
        #expect(hair.boundingBox.width > 15 && hair.boundingBox.height > 5)
    }
}
