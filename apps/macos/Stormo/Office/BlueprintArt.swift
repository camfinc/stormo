import AppKit
import SpriteKit
import StormoKit

enum BlueprintArt {
    static let paperColor = "#f3efe6"
    static let inkColor = "#1c1f26"

    /// One strand of the bus from the rack row to a room (nil: the lobby's people), in floor points:
    /// out the side of the rack row, along the hall, in at the room's door. `lane` offsets the
    /// strand (−4, 0, 4) without the three ever crossing. The live link runs on lane 0.
    static func busRoute(_ p: FloorPlan, office: FloorPlan.Office?, side: FloorPlan.Side, lane: CGFloat) -> [CGPoint]? {
        guard let hall = p.halls[side], !p.racks.isEmpty, let door = office?.door ?? p.lobbyDoors[side] else { return nil }
        let left = side == .left
        let x0 = left ? p.racks.map(\.rect.minX).min()! - 6 : p.racks.map(\.rect.maxX).max()! + 6
        let y0 = p.coreRack.midY + lane
        let hx = hall.midX + (left ? lane : -lane)
        let dy = door.midY + lane
        let room = office?.rect ?? p.lobby
        // Into an office it turns away from the middle; into the lobby, towards it.
        let inside = (office != nil) == left ? room.maxX - 30 : room.minX + 30
        return [CGPoint(x: x0, y: y0), CGPoint(x: hx, y: y0), CGPoint(x: hx, y: dy), CGPoint(x: inside, y: dy)]
    }

    /// Where the SWARM CORE telemetry callout's text starts (its leader is drawn in the floor).
    static func calloutPoint(_ p: FloorPlan) -> CGPoint {
        CGPoint(x: p.coreRack.maxX + 26, y: p.coreRack.maxY + 30)
    }

    static func texture(_ input: BuildingArt.Input) -> SKTexture {
        Art.texture(input.plan.size) { Draft(ctx: $0).draw(input) }
    }

    private struct Draft {
        let ctx: CGContext
        let ink = Art.color(inkColor)
        let paper = Art.color(paperColor)
        let wash = Art.color("#ebe6da", 0.6)

        func local(_ x: CGFloat, _ y: CGFloat, angle: CGFloat = 0, _ draw: () -> Void) {
            ctx.saveGState()
            ctx.translateBy(x: x, y: y)
            ctx.rotate(by: angle)
            draw()
            ctx.restoreGState()
        }

        func line(_ x: CGFloat, _ y: CGFloat, _ u: CGFloat, _ v: CGFloat, width: CGFloat = 1) {
            Art.line(ctx, CGPoint(x: x, y: y), CGPoint(x: u, y: v), ink, width: width)
        }

        func box(_ r: CGRect, radius: CGFloat = 0) {
            Art.fill(ctx, r, wash, radius: radius)
            Art.stroke(ctx, r, ink, width: 1, radius: radius)
        }

        func box(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat, radius: CGFloat = 0) {
            box(CGRect(x: x, y: y, width: w, height: h), radius: radius)
        }

        func circle(_ x: CGFloat, _ y: CGFloat, _ radius: CGFloat) {
            let r = CGRect(x: x - radius, y: y - radius, width: radius * 2, height: radius * 2)
            ctx.setFillColor(wash)
            ctx.setStrokeColor(ink)
            ctx.setLineWidth(1)
            ctx.fillEllipse(in: r)
            ctx.strokeEllipse(in: r)
        }

        func label(_ text: String, _ x: CGFloat, _ y: CGFloat, title: Bool = false,
                   width: CGFloat = .greatestFiniteMagnitude, color: String = BlueprintArt.inkColor) {
            let s = Art.attributed(text, Art.font(title ? 12.5 : 8.5, weight: title ? .semibold : .medium,
                                                  mono: !title), Art.nsColor(color), kern: title ? 1.6 : 0.6)
            local(x, y) {
                let scale = min(1, width / max(1, s.size().width))
                ctx.scaleBy(x: scale, y: scale)
                s.draw(at: .zero)
            }
        }

        func draw(_ input: BuildingArt.Input) {
            let plan = input.plan
            let bounds = CGRect(origin: .zero, size: plan.size)
            // Clean vellum: no grid. The drawing's weight is in its walls.
            Art.fill(ctx, bounds, paper)
            buses(plan, occupied: Set(input.agents.values.map(\.unit)))
            for room in plan.offices {
                let r = room.rect
                roomName(input.look.shortName(room.unit.name).uppercased(), centerX: r.midX, y: r.minY + 22, width: r.width - 200)
                wallSymbol(room.wall, in: r)
            }
            for zone in plan.zones { zoneFurniture(zone) }
            if plan.hasServerRoom { server(plan, count: input.agents.count) }
            lobby(plan)
            StairArt.draw(ctx, plan, ink: .init(tread: nil, line: ink, text: Art.nsColor(inkColor)))
            for ws in plan.workstations {
                let count = ws.agent.flatMap { input.agents[$0] }.map { input.look.desk(for: $0).apps.count } ?? 1
                workstation(ws, monitors: count)
            }
            walls(plan, bounds)
            indices(bounds)
        }

        /// A room's name, centred, in light spaced capitals (the plan's own lettering, not a UI label).
        func roomName(_ text: String, centerX: CGFloat, y: CGFloat, width: CGFloat) {
            let s = Art.attributed(text, Art.font(16, weight: .regular), Art.nsColor(BlueprintArt.inkColor), kern: 2.6)
            let scale = min(1, max(60, width) / max(1, s.size().width))
            local(centerX - s.size().width * scale / 2, y) {
                ctx.scaleBy(x: scale, y: scale)
                s.draw(at: .zero)
            }
        }

        /// The quiet data buses: three strands from the rack row, out through the hall, into every
        /// room with people in it (the live link over one of them brightens while a call runs).
        func buses(_ p: FloorPlan, occupied: Set<String>) {
            var targets: [(FloorPlan.Office?, FloorPlan.Side)] = p.offices.filter { occupied.contains($0.unit.id) }.map { ($0, $0.side) }
            if p.workstations.contains(where: { $0.office == nil && $0.agent != nil }) {
                targets += [(nil, .left)]
            }
            for (office, side) in targets {
                let mix: CGFloat = side == .left ? 0.20 : 0.74
                let color = Art.mix("#2dd4bf", "#6366f1", mix).copy(alpha: 0.5) ?? Art.color("#2dd4bf", 0.5)
                for lane in [-4, 0, 4] as [CGFloat] {
                    guard let route = BlueprintArt.busRoute(p, office: office, side: side, lane: lane) else { continue }
                    ctx.saveGState()
                    ctx.setStrokeColor(color)
                    ctx.setLineWidth(lane == 0 ? 1.3 : 0.9)
                    ctx.setLineJoin(.round)
                    ctx.addLines(between: route)
                    ctx.strokePath()
                    ctx.restoreGState()
                    if lane == 0 {
                        for corner in route.dropFirst().dropLast() + [route[0], route[route.count - 1]] {
                            let r = CGRect(x: corner.x - 2.4, y: corner.y - 2.4, width: 4.8, height: 4.8)
                            ctx.setFillColor(paper)
                            ctx.fillEllipse(in: r)
                            ctx.setStrokeColor(color.copy(alpha: 0.8) ?? color)
                            ctx.setLineWidth(1)
                            ctx.strokeEllipse(in: r)
                        }
                    }
                }
            }
        }

        func indices(_ r: CGRect) {
            for (i, row) in ["A1", "B1", "C1", "D1"].enumerated() {
                let fraction = (CGFloat(i) + 0.5) / 4
                let x = r.width * fraction, y = r.height * fraction
                for edge in [CGFloat(0), r.height - 12] {
                    label("A\(i + 1)", x - 6, edge, color: "#4a4f5a")
                    line(x - 10, edge + 3, x - 10, edge + 10, width: 0.7)
                }
                for edge in [CGFloat(0), r.width - 12] {
                    local(edge, y + 6, angle: -.pi / 2) {
                        label(row, 0, 0, color: "#4a4f5a")
                    }
                    line(edge + 3, y - 10, edge + 10, y - 10, width: 0.7)
                }
            }
        }

        // Each band occupies the actual space between two rooms. The facade is inset
        // from the sheet edge to reserve an uninterrupted strip for drawing indices.
        func section(_ r: CGRect) {
            Art.fill(ctx, r, paper)
            ctx.saveGState()
            ctx.clip(to: r)
            ctx.setStrokeColor(Art.color(BlueprintArt.inkColor, 0.55))
            ctx.setLineWidth(0.7)
            for x in stride(from: r.minX - r.height, through: r.maxX, by: 5) {
                ctx.move(to: CGPoint(x: x, y: r.maxY))
                ctx.addLine(to: CGPoint(x: x + r.height, y: r.minY))
            }
            ctx.strokePath()
            ctx.restoreGState()
            Art.stroke(ctx, r, ink, width: 1.2)
        }

        /// One run of poché wall: two ink faces, a 45° hatch between them, open at its doorways
        /// (with jambs). Ends that meet another wall run on a little, so a T-junction has no line across it.
        func poche(_ band: CGRect, openings: [CGRect], vertical: Bool) {
            let lo = vertical ? band.minY : band.minX, hi = vertical ? band.maxY : band.maxX
            var cuts: [ClosedRange<CGFloat>] = openings.map { vertical ? $0.minY...$0.maxY : $0.minX...$0.maxX }
                .filter { $0.upperBound > lo && $0.lowerBound < hi }.sorted { $0.lowerBound < $1.lowerBound }
            cuts.append(hi...hi)
            var from = lo, fromDoor = false
            for cut in cuts {
                let to = max(from, cut.lowerBound), toDoor = cut.lowerBound < hi
                if to - from > 0.5 {
                    let a = from - (fromDoor ? 0 : 1.6), b = to + (toDoor ? 0 : 1.6)
                    let piece = vertical ? CGRect(x: band.minX, y: a, width: band.width, height: b - a)
                                         : CGRect(x: a, y: band.minY, width: b - a, height: band.height)
                    Art.fill(ctx, piece, paper)
                    ctx.saveGState()
                    ctx.clip(to: piece)
                    ctx.setStrokeColor(Art.color(BlueprintArt.inkColor, 0.62))
                    ctx.setLineWidth(0.6)
                    let span = piece.width + piece.height
                    for t in stride(from: -span, through: span, by: 3.4) {
                        ctx.move(to: CGPoint(x: piece.minX + t, y: piece.maxY))
                        ctx.addLine(to: CGPoint(x: piece.minX + t + piece.height, y: piece.minY))
                    }
                    ctx.strokePath()
                    ctx.restoreGState()
                    let faces: [(CGPoint, CGPoint)] = vertical
                        ? [(CGPoint(x: band.minX, y: a), CGPoint(x: band.minX, y: b)), (CGPoint(x: band.maxX, y: a), CGPoint(x: band.maxX, y: b))]
                        : [(CGPoint(x: a, y: band.minY), CGPoint(x: b, y: band.minY)), (CGPoint(x: a, y: band.maxY), CGPoint(x: b, y: band.maxY))]
                    for (u, v) in faces { Art.line(ctx, u, v, ink, width: 1.5) }
                    for (edge, door) in [(a, fromDoor), (b, toDoor)] where door {
                        if vertical { Art.line(ctx, CGPoint(x: band.minX, y: edge), CGPoint(x: band.maxX, y: edge), ink, width: 1.2) }
                        else { Art.line(ctx, CGPoint(x: edge, y: band.minY), CGPoint(x: edge, y: band.maxY), ink, width: 1.2) }
                    }
                }
                from = cut.upperBound
                fromDoor = true
            }
        }

        /// The plan's walls (FloorPlan.walls), heavier than the floor's thin gaps: the shell drawn
        /// on the sheet's frame (inside the index margin), the inner walls where they stand.
        func walls(_ p: FloorPlan, _ bounds: CGRect) {
            let frame = bounds.insetBy(dx: 13, dy: 13), t: CGFloat = 8
            for wall in p.walls where !wall.outer {
                var band = wall.rect.intersection(frame)
                guard !band.isNull else { continue }
                band = wall.vertical ? band.insetBy(dx: -1.5, dy: 0) : band.insetBy(dx: 0, dy: -1.5)
                poche(band, openings: wall.openings, vertical: wall.vertical)
            }
            let e = p.entrance
            poche(CGRect(x: frame.minX, y: frame.minY, width: frame.width, height: t), openings: [], vertical: false)
            poche(CGRect(x: frame.minX, y: frame.maxY - t, width: frame.width, height: t),
                  openings: p.hasServerRoom ? [CGRect(x: e.minX, y: frame.maxY - t, width: e.width, height: t)] : [], vertical: false)
            for x in [frame.minX, frame.maxX - t] {
                poche(CGRect(x: x, y: frame.minY, width: t, height: frame.height), openings: [], vertical: true)
            }
            for room in p.offices {
                for w in room.windows {
                    if w.height > w.width {
                        local(room.side == .left ? frame.minX + t : frame.maxX, w.minY, angle: .pi / 2) {
                            glazing(w.height, thickness: t)
                        }
                    } else {
                        local(w.minX, w.midY < p.size.height / 2 ? frame.minY : frame.maxY - t) { glazing(w.width, thickness: t) }
                    }
                }
                verticalDoor(room.door.insetBy(dx: -1.5, dy: 0), opensLeft: room.side == .left)
            }
            for (side, r) in p.lobbyDoors { verticalDoor(r.insetBy(dx: -1.5, dy: 0), opensLeft: side == .right) }
            if p.hasServerRoom {
                let d = p.serverDoor.insetBy(dx: 0, dy: -1.5)
                local(d.minX, d.minY) { pairedDoor(d.width, thickness: d.height) }
                local(e.minX, frame.maxY - t) { pairedDoor(e.width, thickness: t) }
            }
        }

        func glazing(_ length: CGFloat, thickness t: CGFloat = 6) {
            Art.fill(ctx, CGRect(x: 0, y: -0.4, width: length, height: t + 0.8), paper)
            for y in [CGFloat(0), t / 2, t] { line(0, y, length, y, width: y == t / 2 ? 0.7 : 1.2) }
            line(0, 0, 0, t, width: 1.2)
            line(length, 0, length, t, width: 1.2)
        }

        func verticalDoor(_ r: CGRect, opensLeft: Bool) {
            local(opensLeft ? r.minX : r.maxX, r.minY, angle: .pi / 2) {
                if opensLeft { ctx.scaleBy(x: 1, y: -1) }
                pairedDoor(r.height, thickness: r.width)
            }
        }

        func pairedDoor(_ width: CGFloat, thickness: CGFloat) {
            swing(width / 2, thickness: thickness)
            local(width, 0) {
                ctx.scaleBy(x: -1, y: 1)
                swing(width / 2, thickness: thickness)
            }
        }

        func swing(_ radius: CGFloat, thickness: CGFloat) {
            Art.fill(ctx, CGRect(x: 0, y: -0.6, width: radius, height: thickness + 1.2), paper)
            line(0, 0, 0, thickness)
            line(0, 0, 0, -radius, width: 1.3)
            ctx.setStrokeColor(ink)
            ctx.setLineWidth(0.9)
            ctx.addArc(center: .zero, radius: radius, startAngle: -.pi / 2, endAngle: 0, clockwise: false)
            ctx.strokePath()
        }

        func chair(_ x: CGFloat, _ y: CGFloat, angle: CGFloat = 0, scale: CGFloat = 1) {
            local(x, y, angle: angle) {
                ctx.scaleBy(x: scale, y: scale)
                box(-16, -13, 32, 26, radius: 6)
                box(-17, 10, 34, 5, radius: 2.5)
                for side in [CGFloat(-19), 19] { line(side, -6, side, 7) }
            }
        }

        func workstation(_ ws: FloorPlan.Workstation, monitors: Int) {
            let desk = CGRect(x: ws.rect.minX + 4, y: ws.rect.minY, width: 148, height: 62)
            let seat = OfficeGeometry.chair(ws)
            if ws.agent == nil {
                ctx.saveGState()
                ctx.setLineDash(phase: 0, lengths: [4, 3])
                for r in [desk, seat] { Art.stroke(ctx, r, Art.color("#6b7280"), width: 0.8, radius: 3) }
                ctx.restoreGState()
                return
            }
            box(desk, radius: 2)
            chair(seat.midX, seat.midY)
            for m in OfficeGeometry.monitors(ws, count: monitors) {
                local(m.rect.midX, m.rect.midY, angle: m.angle) {
                    let w = m.rect.width, h = m.rect.height
                    box(-w / 2, -h / 2, w, h, radius: 1)
                    box(-w / 2 + 3, -h / 2 + 3, w - 6, h - 6)
                    line(-6, h / 2 + 2, 6, h / 2 + 2)
                }
            }
            local(desk.minX, desk.minY) {
                box(57, 44, 34, 9, radius: 1)
                line(60, 48, 87, 48, width: 0.7)
                box(96, 43, 6, 10, radius: 3)
                mug(16, 18)
                local(132, 36, angle: -0.22) {
                    box(-7, -10, 14, 20)
                    line(-4, -9, -4, 9)
                }
            }
        }

        func mug(_ x: CGFloat, _ y: CGFloat) {
            box(x + 3, y - 2, 4, 4, radius: 1.5)
            circle(x, y, 4)
        }

        func shelves(_ x: CGFloat, _ y: CGFloat, width: CGFloat) {
            box(x, y, width, 11)
            for i in stride(from: CGFloat(5), to: width - 4, by: 6) {
                line(x + i, y + 1, x + i + 1, y + 10, width: 0.9)
            }
        }

        func studio() {
            ctx.setLineWidth(1)
            ctx.setStrokeColor(ink)
            ctx.move(to: CGPoint(x: -36, y: 10))
            ctx.addQuadCurve(to: CGPoint(x: -22, y: -12), control: CGPoint(x: -36, y: -12))
            ctx.addLine(to: CGPoint(x: 22, y: -12))
            ctx.addQuadCurve(to: CGPoint(x: 36, y: 10), control: CGPoint(x: 36, y: -12))
            ctx.strokePath()
            for i in -1...1 {
                local(CGFloat(i) * 22, 3, angle: CGFloat(i) * 0.45) {
                    box(-2, -4, 4, 4)
                    line(0, 0, -5, 7)
                    line(-5, 7, 5, 7)
                    line(5, 7, 0, 0)
                }
            }
        }

        func sofa(_ r: CGRect) {
            box(r, radius: 2)
            let seat = r.insetBy(dx: 5, dy: 3)
            box(seat)
            line(seat.midX, seat.minY, seat.midX, seat.maxY - 4)
            line(seat.minX, seat.maxY - 4, seat.maxX, seat.maxY - 4)
        }

        func wallSymbol(_ kind: String, in r: CGRect) {
            local(r.maxX - 68, r.minY + 33) {
                switch kind {
                case "shelves": shelves(-36, -8, width: 72)
                case "map":
                    label("N", -30, -16)
                    line(-26, -4, -26, 12)
                    line(-26, -4, -30, 5)
                    line(-30, 5, -22, 5)
                    line(-22, 5, -26, -4)
                    for i in 0..<3 {
                        let x = CGFloat(i) * 9, y = i.isMultiple(of: 2) ? CGFloat(2) : -2
                        line(x, y - 6, x + 9, -y - 6)
                        line(x, y + 8, x + 9, -y + 8)
                        line(x, y - 6, x, y + 8)
                    }
                    line(27, -8, 27, 6)
                case "moodboard":
                    // A pin board on the wall (the studio console belongs to the room's studio zone).
                    box(-36, -11, 62, 3)
                    for (i, x) in [-30, -14, 2, 16].enumerated() {
                        box(CGFloat(x), -6 + CGFloat(i % 2) * 2, 11, 9)
                        circle(CGFloat(x) + 5.5, -6 + CGFloat(i % 2) * 2, 1.2)
                    }
                    label("PIN BOARD", -24, 8)
                case "board":
                    // A whiteboard on the wall with its marker tray (the lounge belongs to the zone).
                    box(-36, -11, 62, 3)
                    box(-30, -6, 50, 2)
                    label("BOARD", -14, 0)
                default: break
                }
            }
        }

        func table(_ x: CGFloat, _ y: CGFloat, radius: CGFloat) {
            circle(x, y, radius)
            for i in 0..<4 {
                local(x, y, angle: .pi / 4 + CGFloat(i) * .pi / 2) {
                    chair(0, radius + 7, scale: 0.42)
                }
            }
        }

        /// A rug as a dashed outline, the furniture standing on it.
        func rug(_ r: CGRect) {
            ctx.saveGState()
            ctx.setLineDash(phase: 0, lengths: [4, 3])
            Art.stroke(ctx, r, Art.color(BlueprintArt.inkColor, 0.55), width: 0.8, radius: 2)
            ctx.restoreGState()
        }

        func zoneFurniture(_ zone: FloorPlan.Zone) {
            let scale = min(1.25, zone.rect.width / 120, zone.rect.height / 88)
            local(zone.rect.midX, zone.rect.midY) {
                ctx.scaleBy(x: scale, y: scale)
                switch zone.kind {
                case .library:
                    rug(CGRect(x: -48, y: -20, width: 96, height: 52))
                    shelves(-44, -36, width: 88)
                    chair(-14, 10, angle: .pi / 5)
                    chair(18, 10, angle: -.pi / 5)
                    circle(2, 18, 6)
                case .huddle:
                    rug(CGRect(x: -36, y: -34, width: 72, height: 68))
                    table(0, 0, radius: 19)
                case .studio:
                    studio()
                    box(-23, 22, 46, 12)
                    label("CONSOLE", -19, 22)
                case .lounge:
                    rug(CGRect(x: -54, y: -30, width: 108, height: 62))
                    sofa(CGRect(x: -40, y: -26, width: 80, height: 22))
                    for x in [-46, 46] as [CGFloat] { chair(x, 4, angle: x < 0 ? .pi / 2 : -.pi / 2, scale: 0.55) }
                    box(-18, 6, 36, 16, radius: 1)
                }
            }
        }

        func server(_ p: FloorPlan, count: Int) {
            let r = p.server
            roomName("SWARM CORE", centerX: r.midX, y: r.minY + 22, width: r.width - 60)
            let rackTop = p.racks.map { $0.rect.minY }.min() ?? r.midY
            let center = CGPoint(x: r.midX, y: (r.minY + 13 + rackTop) / 2)
            OfficeTheme.drawStormoSpiral(ctx, in: CGRect(center: center, size: CGSize(width: 78, height: 78)))
            for rack in p.racks {
                box(rack.rect)
                box(rack.rect.insetBy(dx: 3, dy: 3))
                let units = rack.kind == .fleet ? OfficeGeometry.blades(rack, count: count) : OfficeGeometry.rackUnits(rack)
                for u in units {
                    box(u)
                    line(u.minX + 3, u.minY + 3, u.minX + 3, u.maxY - 3)
                    line(u.maxX - 3, u.minY + 3, u.maxX - 3, u.maxY - 3)
                }
            }
            local(p.dock.x, p.dock.y) {
                line(-10, 0, -22, -12, width: 0.8)
                line(-22, -12, -54, -12, width: 0.8)
                label("DOCK", -52, -23)
            }
            // The telemetry callout's leader: from the core rack's foot out to its text (a live node).
            let c = BlueprintArt.calloutPoint(p)
            line(p.coreRack.maxX - 8, p.coreRack.maxY + 2, c.x - 10, c.y, width: 0.8)
            line(c.x - 10, c.y, c.x - 3, c.y, width: 0.8)
            circle(p.coreRack.maxX - 8, p.coreRack.maxY + 2, 1.6)
        }

        func lobby(_ p: FloorPlan) {
            let open = (p.counter.maxY + (p.sofa.isEmpty ? p.lobby.maxY - 60 : p.sofa.minY)) / 2
            roomName("COMMONS / LOBBY", centerX: p.lobby.midX, y: open - 10, width: p.lobby.width - 60)
            for r in [p.counter, p.fridge, p.sink, p.espresso, p.cooler, p.coffeeTable] { box(r, radius: 1) }
            line(p.fridge.minX + 3, p.fridge.midY, p.fridge.maxX - 3, p.fridge.midY)
            circle(p.sink.midX, p.sink.midY, 1.5)
            circle(p.cooler.midX, p.cooler.midY, 6)
            mug(p.espresso.maxX + 8, p.espresso.midY)
            label("ESPRESSO BAR", p.counter.minX + 3, p.counter.maxY + 3)
            sofa(p.sofa)
            for r in p.cafeTables { table(r.midX, r.midY, radius: r.width / 2) }
            for r in p.clocks where p.lobby.contains(r) {
                local(r.midX, r.midY) {
                    circle(0, 0, 11)
                    for i in 0..<12 {
                        local(0, 0, angle: CGFloat(i) * .pi / 6) { line(0, -10, 0, -8.5, width: 0.7) }
                    }
                }
            }
        }
    }
}
