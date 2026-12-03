import AppKit
import SpriteKit
import StormoKit

/// Everything that does not move, drawn once per floor plan: walls, floors, furniture, desks.
/// What changes (screens, chairs, lights, people) are nodes on top (OfficeScene).
enum BuildingArt {
    static let wallColor = OfficeTheme.wallCap
    static let ink = OfficeTheme.ink, ink2 = OfficeTheme.ink2, ink3 = OfficeTheme.ink3, line = OfficeTheme.line


    struct Input {
        var plan: FloorPlan
        var look: OfficeLook
        var agents: [String: FleetAgent]
        var groupName: String
    }

    static func texture(_ input: Input) -> SKTexture {
        Art.texture(input.plan.size) { ctx in draw(ctx, input) }
    }

    static func draw(_ ctx: CGContext, _ input: Input) {
        let plan = input.plan
        // Edge to edge: the outer wall runs to the view's edges, no rounded page corners.
        Art.fill(ctx, CGRect(origin: .zero, size: plan.size), Art.color(wallColor))
        for (_, rect) in plan.halls { hallway(ctx, rect) }
        for office in plan.offices { room(ctx, office, input.look) }
        serverRoom(ctx, plan, groupName: input.look.shortName(input.groupName))
        lobby(ctx, plan)
        for z in plan.zones {
            FurnitureArt.zone(ctx, z, hue: input.look.hue(unit: z.unit), floor: input.look.floor(unit: z.unit))
        }
        for ws in plan.workstations {
            FurnitureArt.workstation(ctx, ws, agent: ws.agent.flatMap { input.agents[$0] }, look: input.look)
        }
    }

    /// Enumerate material courses in local coordinates so a room can move without changing its finish.
    private static func tiles(_ r: CGRect, width: CGFloat, height: CGFloat,
                              _ paint: (CGRect, Int, Int) -> Void) {
        for row in 0..<Int(ceil(r.height / height)) {
            for col in 0..<Int(ceil(r.width / width)) {
                paint(CGRect(x: r.minX + CGFloat(col) * width, y: r.minY + CGFloat(row) * height,
                             width: width, height: height), row, col)
            }
        }
    }

    private static func bevel(_ ctx: CGContext, _ r: CGRect) {
        Art.fill(ctx, CGRect(x: r.minX, y: r.minY, width: r.width, height: 1), Art.color(OfficeTheme.wallBevel))
        Art.fill(ctx, CGRect(x: r.minX, y: r.minY, width: 1, height: r.height), Art.color(OfficeTheme.wallBevel))
    }

    static func hallway(_ ctx: CGContext, _ r: CGRect) {
        Art.fill(ctx, r, Art.color(OfficeTheme.hallTrim))
        let field = r.insetBy(dx: 4, dy: 2)
        ctx.saveGState()
        ctx.clip(to: field)
        tiles(field, width: field.width / 2, height: 54) { tile, row, col in
            let stone = (row + col).isMultiple(of: 3) ? OfficeTheme.hallTileAlt : OfficeTheme.hallFloor
            Art.fill(ctx, tile.insetBy(dx: 0.4, dy: 0.4), Art.color(stone))
        }
        ctx.restoreGState()
        bevel(ctx, r)
        let plate = CGRect(x: r.midX - 14, y: r.minY + 6, width: 28, height: 10)
        Art.vgradient(ctx, plate, Art.color("#484640"), Art.color("#2f3035"), radius: 1)
        let exit = Art.attributed("EXIT", Art.font(6, mono: true), Art.nsColor(ink2), kern: 1)
        Art.text(exit, at: CGPoint(x: plate.midX - exit.size().width / 2, y: plate.midY - exit.size().height / 2))
    }

    static func floorMaterial(_ ctx: CGContext, _ r: CGRect, _ kind: String) {
        ctx.saveGState()
        ctx.clip(to: r)
        switch kind {
        case "wood":
            Art.fill(ctx, r, Art.color("#332920"))
            for col in 0..<Int(ceil(r.width / 34)) {
                let x = r.minX + CGFloat(col) * 34
                var y = r.minY - CGFloat((col * 61) % 147)
                var seed = UInt32(truncatingIfNeeded: col * 7919)
                while y < r.maxY {
                    let plank = CGRect(x: x, y: y, width: 34, height: 147)
                    Art.fill(ctx, plank, Art.mix("#30261f", "#59422d", Art.hashUnit(seed)))
                    Art.stroke(ctx, plank, Art.color("#1c140e", 0.45), width: 0.8)
                    for i in 1...4 {
                        let offset = Art.hashUnit(seed &+ UInt32(i)) * 30 + 2
                        let start = y + Art.hashUnit(seed &+ UInt32(i + 4)) * 85 + 2
                        Art.line(ctx, CGPoint(x: x + offset, y: start), CGPoint(x: x + offset + 0.6, y: start + 54),
                                 Art.color("#e8bf8c", 0.07), width: 0.65)
                    }
                    y += plank.height
                    seed &+= 31
                }
            }
        case "carpet":
            Art.fill(ctx, r, Art.color("#181c26"))
            let rug = r.insetBy(dx: 28, dy: 32)
            Art.fill(ctx, rug, Art.color("#202430"), radius: 5)
            Art.stroke(ctx, rug.insetBy(dx: 3, dy: 3), Art.color("#ac9c90", 0.16), width: 1, radius: 3)
            for x in stride(from: r.minX, to: r.maxX, by: 4) {
                Art.line(ctx, CGPoint(x: x, y: r.minY), CGPoint(x: x, y: r.maxY),
                         Art.color("#b5a7a4", 0.055), width: 0.7)
            }
            for y in stride(from: r.minY, to: r.maxY, by: 3) {
                Art.line(ctx, CGPoint(x: r.minX, y: y), CGPoint(x: r.maxX, y: y),
                         Art.color("#000000", 0.14), width: 0.8, dash: [2, 2])
            }
        case "concrete":
            Art.vgradient(ctx, r, Art.color("#242428"), Art.color("#1a1b1f"))
            tiles(r, width: 90, height: 90) { tile, row, col in
                let t = Art.hashUnit(UInt32(truncatingIfNeeded: row * 193 + col))
                ctx.saveGState()
                ctx.translateBy(x: tile.midX + (t - 0.5) * 58, y: tile.midY)
                ctx.rotate(by: (t - 0.5) * 1.4)
                ctx.scaleBy(x: 1.4, y: 0.65)
                Art.glow(ctx, center: .zero, radius: 34 + t * 38, Art.color("#ded3c6", 0.03))
                ctx.restoreGState()
                Art.stroke(ctx, tile, Art.color("#090a0d", 0.22), width: 0.8)
            }
        case "library":
            Art.fill(ctx, r, Art.color("#23241e"))
            tiles(r, width: 36, height: 36) { tile, row, col in
                for i in 0..<4 {
                    let strip = (row + col).isMultiple(of: 2)
                        ? CGRect(x: tile.minX + CGFloat(i * 9), y: tile.minY, width: 9, height: 36)
                        : CGRect(x: tile.minX, y: tile.minY + CGFloat(i * 9), width: 36, height: 9)
                    let t = Art.hashUnit(UInt32(truncatingIfNeeded: row * 199 + col * 17 + i))
                    Art.fill(ctx, strip.insetBy(dx: 0.35, dy: 0.35), Art.mix("#33352d", "#4b3b30", t))
                    Art.innerShadowLeft(ctx, strip, width: 2, alpha: 0.12)
                }
            }
        default:
            Art.fill(ctx, r, Art.color("#202027"))
        }
        for fx in [0.26, 0.74] {
            Art.glow(ctx, center: CGPoint(x: r.minX + r.width * fx, y: r.midY),
                     radius: min(r.height, r.width) * 0.47, Art.color("#ffdfae", 0.075))
        }
        ctx.restoreGState()
    }

    private static func northWall(_ ctx: CGContext, _ r: CGRect, hue: String) {
        let (face, floor) = r.divided(atDistance: FloorPlan.wallFaceHeight, from: .minYEdge)
        Art.vgradient(ctx, face, Art.mix(OfficeTheme.wallFaceTop, hue, 0.08), Art.mix(OfficeTheme.wallFaceBottom, hue, 0.06))
        Art.fill(ctx, CGRect(x: face.minX, y: face.minY + 1, width: face.width, height: 1.5), Art.color(hue, 0.35))
        Art.fill(ctx, CGRect(x: face.minX, y: face.maxY - 3, width: face.width, height: 3), Art.color(OfficeTheme.baseboard))
        Art.innerShadowTop(ctx, floor, height: 18, alpha: 0.34)
        Art.innerShadowLeft(ctx, floor, width: 14, alpha: 0.22)
        bevel(ctx, r)
    }

    private static func plaque(_ ctx: CGContext, _ r: CGRect, name: String, hue: String, available: CGFloat) {
        let x = r.minX + 16, y = r.minY + FloorPlan.wallFaceHeight / 2
        Art.fill(ctx, CGRect(x: x, y: y - 6, width: 3, height: 12), Art.color(hue))
        let text = Art.attributed(name.uppercased(), Art.font(11, weight: .semibold, mono: true), Art.nsColor(ink), kern: 1.8)
        let size = text.size()
        let scale = min(1, available / max(1, size.width))
        ctx.saveGState()
        ctx.translateBy(x: x + 10, y: y - size.height * scale / 2)
        ctx.scaleBy(x: scale, y: scale)
        Art.text(text, at: .zero)
        ctx.restoreGState()
    }

    static func room(_ ctx: CGContext, _ o: FloorPlan.Office, _ look: OfficeLook) {
        floorMaterial(ctx, o.rect, o.floor)
        northWall(ctx, o.rect, hue: o.hue)
        for w in o.windows { window(ctx, w) }
        door(ctx, o.door, opensInto: o.side == .left ? .left : .right)
        plaque(ctx, o.rect, name: look.shortName(o.unit.name), hue: o.hue, available: o.rect.width - 188)
        FurnitureArt.wallArt(ctx, o.wall, wallRect: CGRect(x: o.rect.maxX - 154, y: o.rect.minY + 3, width: 112, height: 21), hue: o.hue)
        FurnitureArt.plant(ctx, CGRect(x: o.rect.maxX - 38, y: o.rect.minY + FloorPlan.wallFaceHeight + 6, width: 28, height: 28),
                           variant: Int(OfficeLook.hash(o.unit.id)))
    }

    static func window(_ ctx: CGContext, _ r: CGRect) {
        let vertical = r.height > r.width
        ctx.saveGState()
        ctx.setShadow(offset: .zero, blur: 5, color: Art.color(OfficeTheme.glassTint, 0.12))
        Art.fill(ctx, r, Art.color(OfficeTheme.glassMullion))
        ctx.restoreGState()
        let frame = r.insetBy(dx: 1.25, dy: 1.25)
        ctx.saveGState()
        ctx.clip(to: frame)
        tiles(frame, width: vertical ? frame.width : 55, height: vertical ? 55 : frame.height) { tile, _, _ in
            let pane = tile.insetBy(dx: vertical ? 0 : 1, dy: vertical ? 1 : 0)
            Art.fill(ctx, pane, Art.color(OfficeTheme.glassTint, 0.38))
            Art.stroke(ctx, pane, Art.color("#ebece5", 0.21), width: 0.7)
            Art.line(ctx, CGPoint(x: pane.midX - 3, y: pane.midY + 4), CGPoint(x: pane.midX + 3, y: pane.midY - 4),
                     Art.color("#daedea", 0.36), width: 0.8)
        }
        ctx.restoreGState()
    }

    enum DoorSwing { case left, right, up }

    /// An opening in the wall with the leaf swung into the room and its arc on the floor.
    static func door(_ ctx: CGContext, _ r: CGRect, opensInto: DoorSwing) {
        Art.fill(ctx, r, Art.color("#24252d"))
        let jamb = Art.color("#57514b")
        let horizontal = r.width > r.height
        for edge in horizontal ? [CGRectEdge.minXEdge, .maxXEdge] : [.minYEdge, .maxYEdge] {
            Art.fill(ctx, r.divided(atDistance: 2, from: edge).slice, jamb)
        }
        let leaf = Art.color("#786653"), arc = Art.color(ink2, 0.14)
        ctx.saveGState()
        ctx.setLineDash(phase: 0, lengths: [3, 3])
        ctx.setStrokeColor(arc)
        ctx.setLineWidth(1)
        switch opensInto {
        case .left:  // hinge on the room's right wall, leaf into the room
            let hinge = CGPoint(x: r.minX, y: r.minY + 2)
            ctx.addArc(center: hinge, radius: 54, startAngle: .pi, endAngle: .pi / 2, clockwise: true)
            ctx.strokePath()
            ctx.restoreGState()
            Art.line(ctx, hinge, CGPoint(x: hinge.x - 54, y: hinge.y), leaf, width: 3)
        case .right:
            let hinge = CGPoint(x: r.maxX, y: r.minY + 2)
            ctx.addArc(center: hinge, radius: 54, startAngle: 0, endAngle: .pi / 2, clockwise: false)
            ctx.strokePath()
            ctx.restoreGState()
            Art.line(ctx, hinge, CGPoint(x: hinge.x + 54, y: hinge.y), leaf, width: 3)
        case .up:  // a door in a bottom wall, opening up into the room above
            let hinge = CGPoint(x: r.minX + 2, y: r.minY)
            ctx.addArc(center: hinge, radius: 54, startAngle: -.pi / 2, endAngle: 0, clockwise: false)
            ctx.strokePath()
            ctx.restoreGState()
            Art.line(ctx, hinge, CGPoint(x: hinge.x, y: hinge.y - 54), leaf, width: 3)
        }
    }

    static func wallArt(_ ctx: CGContext, _ kind: String, topRight: CGPoint) {
        // Fit the legacy furniture adapter inside the wall until its replacement is available.
        ctx.saveGState()
        defer { ctx.restoreGState() }
        ctx.translateBy(x: topRight.x, y: topRight.y)
        ctx.scaleBy(x: 0.8, y: 0.5)
        ctx.translateBy(x: -topRight.x, y: -topRight.y)
        switch kind {
        case "map":
            let r = CGRect(x: topRight.x - 92, y: topRight.y, width: 92, height: 30)
            Art.stroke(ctx, r.insetBy(dx: -2, dy: -2), Art.color("#6b4f36"), width: 2)
            Art.fill(ctx, r, Art.color("#1e3a5f"))
            for (cx, cy, rx, ry) in [(0.24, 0.38, 0.14, 0.3), (0.33, 0.72, 0.09, 0.26), (0.58, 0.34, 0.18, 0.24), (0.6, 0.7, 0.08, 0.22), (0.8, 0.7, 0.12, 0.18)] {
                ctx.setFillColor(Art.color("#3f7a5c"))
                ctx.fillEllipse(in: CGRect(x: r.minX + r.width * (cx - rx / 2), y: r.minY + r.height * (cy - ry / 2), width: r.width * rx, height: r.height * ry))
            }
            Art.circle(ctx, CGPoint(x: r.minX + r.width * 0.22, y: r.minY + r.height * 0.4), 1.6, Art.color("#f87171"))
            Art.circle(ctx, CGPoint(x: r.minX + r.width * 0.63, y: r.minY + r.height * 0.62), 1.6, Art.color("#f87171"))
        case "board":
            let r = CGRect(x: topRight.x - 92, y: topRight.y, width: 92, height: 10)
            Art.stroke(ctx, r.insetBy(dx: -2, dy: -2), Art.color("#46586b"), width: 2)
            Art.fill(ctx, r, Art.color("#dbe3ea"))
            Art.line(ctx, CGPoint(x: r.minX + 10, y: r.minY + 4), CGPoint(x: r.minX + 50, y: r.minY + 4), Art.color("#2563eb"), width: 2, dash: [6, 3])
        case "moodboard":
            let r = CGRect(x: topRight.x - 84, y: topRight.y, width: 84, height: 26)
            Art.stroke(ctx, r.insetBy(dx: -2, dy: -2), Art.color("#6b4f36"), width: 2)
            Art.fill(ctx, r, Art.color("#b08a5e"))
            for (x, y, w, h, c) in [(6.0, 5.0, 14.0, 10.0, "#f472b6"), (26, 9, 12, 12, "#fbbf24"), (44, 4, 16, 10, "#60a5fa"), (64, 10, 12, 12, "#e8eef5")] {
                Art.fill(ctx, CGRect(x: r.minX + x, y: r.minY + y, width: w, height: h), Art.color(c))
            }
        default:  // shelves
            let r = CGRect(x: topRight.x - 120, y: topRight.y, width: 120, height: 12)
            Art.stroke(ctx, r.insetBy(dx: -2, dy: -2), Art.color("#4a3524"), width: 2)
            books(ctx, r, horizontal: true)
        }
    }

    /// Book spines in a strip.
    static func books(_ ctx: CGContext, _ r: CGRect, horizontal: Bool) {
        let colors = [("#b45309", 4.0), ("#1d4ed8", 4.0), ("#15803d", 3.0), ("#9f1239", 4.0), ("#a16207", 3.0), ("#3f2a1c", 2.0)]
        var p: CGFloat = 0
        var i = 0
        let length = horizontal ? r.width : r.height
        while p < length {
            let (c, w) = colors[i % colors.count]
            let seg = min(CGFloat(w), length - p)
            Art.fill(ctx, horizontal ? CGRect(x: r.minX + p, y: r.minY, width: seg, height: r.height) : CGRect(x: r.minX, y: r.minY + p, width: r.width, height: seg), Art.color(c))
            p += CGFloat(w)
            i += 1
        }
    }

    static func plant(_ ctx: CGContext, _ r: CGRect) {
        let c = CGPoint(x: r.midX, y: r.midY), s = r.width / 30
        Art.circle(ctx, c, 15 * s, Art.color("#2a2018"))
        Art.circle(ctx, c, 12 * s, Art.color("#3f2f22"))
        Art.circle(ctx, CGPoint(x: r.minX + r.width * 0.45, y: r.minY + r.height * 0.7), 6 * s, Art.color("#16a34a"))
        Art.circle(ctx, CGPoint(x: r.minX + r.width * 0.68, y: r.minY + r.height * 0.4), 6 * s, Art.color("#22c55e"))
        Art.circle(ctx, CGPoint(x: r.minX + r.width * 0.35, y: r.minY + r.height * 0.35), 5 * s, Art.color("#4ade80"))
    }

    // MARK: Server room

    static func serverRoom(_ ctx: CGContext, _ plan: FloorPlan, groupName: String) {
        let r = plan.server
        let teal = "#2dd4bf", indigo = "#818cf8"
        ctx.saveGState()
        ctx.clip(to: r)
        Art.fill(ctx, r, Art.color("#121518"))
        tiles(r, width: 30, height: 30) { tile, row, col in
            let t = Art.hashUnit(UInt32(truncatingIfNeeded: row * 173 + col))
            Art.fill(ctx, tile.insetBy(dx: 0.6, dy: 0.6), Art.mix("#202328", "#292b30", t))
            Art.fill(ctx, CGRect(x: tile.minX + 1, y: tile.minY + 1, width: 28, height: 0.6), Art.color(ink2, 0.12))
        }
        let row = plan.racks.reduce(CGRect.null) { $0.union($1.rect) }
        let fiber = CGRect(x: row.minX - 6, y: row.maxY + 2, width: row.width + 12, height: 1.5)
        Art.hgradient(ctx, fiber, Art.color(teal, 0.38), Art.color(indigo, 0.38))
        for (x, tint) in [(row.midX - row.width / 4, teal), (row.midX + row.width / 4, indigo)] {
            Art.glow(ctx, center: CGPoint(x: x, y: row.maxY), radius: 85, Art.color(tint, 0.13))
        }
        ctx.restoreGState()
        northWall(ctx, r, hue: teal)
        plaque(ctx, r, name: groupName.isEmpty ? "Server room" : "Server room · " + groupName, hue: teal, available: r.width - 42)
        for x in [r.minX - 6, r.maxX] {
            window(ctx, CGRect(x: x, y: r.minY, width: 6, height: r.height))
        }
        door(ctx, plan.serverDoor, opensInto: .up)
        let tray = CGRect(x: r.minX + r.width * 0.12, y: r.minY + 46, width: r.width * 0.76, height: 7)
        Art.vgradient(ctx, tray, Art.color("#656568"), Art.color("#323438"), radius: 1)
        Art.line(ctx, CGPoint(x: tray.minX + 2, y: tray.midY), CGPoint(x: tray.maxX - 2, y: tray.midY),
                 Art.color("#1b1d22"), width: 3, dash: [7, 2])
        for rack in plan.racks { rackFrame(ctx, rack) }
        let crac = OfficeGeometry.crac(plan)
        Art.box25D(ctx, crac, top: Art.color("#7c8080"), front: Art.color("#44484b"), edgeHeight: 6, radius: 3)
        for i in 0..<4 {
            let y = crac.maxY - 11 - CGFloat(i * 2)
            Art.line(ctx, CGPoint(x: crac.minX + 4, y: y), CGPoint(x: crac.maxX - 4, y: y), Art.color("#303439"), width: 1)
        }
        let bottle = CGRect(x: r.minX + 12, y: r.maxY - 30, width: 8, height: 14)
        Art.fill(ctx, bottle.offsetBy(dx: 1, dy: -3).insetBy(dx: 2, dy: 0), Art.color(ink3), radius: 1)
        Art.hgradient(ctx, bottle, Art.color("#9c4d42"), Art.color("#552a28"), radius: 3)
        Art.circle(ctx, plan.dock, 16, Art.color("#171c20"))
        Art.circle(ctx, plan.dock, 14, Art.color(teal, 0.36))
        Art.circle(ctx, plan.dock, 12.5, Art.color("#202528"))
    }

    static func rackFrame(_ ctx: CGContext, _ rack: FloorPlan.Rack) {
        let r = rack.rect
        let cabinet = r.union(CGRect(x: r.minX, y: r.minY - 5, width: r.width, height: 5))
        Art.box25D(ctx, cabinet, top: Art.color("#22252a"), front: Art.color("#353942"),
                   edgeHeight: r.height - 1, radius: 3)
        Art.fill(ctx, r.insetBy(dx: 3, dy: 4), Art.color("#191c22"), radius: 2)
        if rack.kind == .core {
            let spiral = CGRect(x: r.midX - 6, y: OfficeGeometry.rackLabelY(rack) - 10, width: 12, height: 10)
            OfficeTheme.drawStormoSpiral(ctx, in: spiral, alpha: 0.48)
        }
        for u in OfficeGeometry.rackUnits(rack) {
            Art.fill(ctx, u, Art.color("#090b10"), radius: 2)
            Art.fill(ctx, CGRect(x: u.minX + (rack.kind == .core ? 38 : 22), y: u.midY - 1, width: u.width - (rack.kind == .core ? 44 : 26), height: 2), Art.color("#233140"), radius: 1)
        }
        let label: String
        switch rack.kind {
        case .net: label = "NET"
        case .core: label = "SWARM CORE"
        case .fleet: label = "AGENTS"
        case .ups: label = "UPS"
        }
        let t = Art.attributed(label, Art.font(rack.kind == .core ? 10 : 8.5, weight: .bold, mono: true), Art.nsColor(rack.kind == .core ? ink2 : ink3), kern: 1.4)
        let s = t.size()
        Art.text(t, at: CGPoint(x: r.midX - s.width / 2, y: OfficeGeometry.rackLabelY(rack)))
    }

    // MARK: Lobby

    static func lobby(_ ctx: CGContext, _ plan: FloorPlan) {
        let r = plan.lobby
        Art.fill(ctx, r, Art.color("#222126"))
        ctx.saveGState()
        ctx.clip(to: r)
        tiles(r, width: 10, height: 10) { tile, row, col in
            let seed = UInt32(truncatingIfNeeded: (row * 193 + col) * 5)
            let x = tile.minX + Art.hashUnit(seed) * 10
            let y = tile.minY + Art.hashUnit(seed &+ 1) * 10
            let w = 0.6 + Art.hashUnit(seed &+ 2) * 1.9
            ctx.setFillColor(Art.color((row + col).isMultiple(of: 3) ? "#c2a184" : "#b9b9b5", 0.15))
            ctx.move(to: CGPoint(x: x, y: y))
            ctx.addLine(to: CGPoint(x: x + w, y: y - 0.7))
            ctx.addLine(to: CGPoint(x: x + 0.5, y: y + 1.3))
            ctx.fillPath()
        }
        Art.glow(ctx, center: CGPoint(x: r.midX, y: r.midY), radius: r.width * 0.53, Art.color("#ffddb0", 0.07))
        ctx.restoreGState()
        northWall(ctx, r, hue: "#b29976")
        plaque(ctx, r, name: "Lobby · kitchen", hue: "#b29976", available: r.width - 42)
        for (side, d) in plan.lobbyDoors { door(ctx, d, opensInto: side == .left ? .right : .left) }
        if let first = plan.clocks.first, let last = plan.clocks.last {
            Art.fill(ctx, first.union(last).insetBy(dx: -3, dy: -2), Art.color(OfficeTheme.wallBevel), radius: 3)
        }
        for clock in plan.clocks {
            Art.fill(ctx, clock, Art.color(OfficeTheme.pillBg), radius: 2)
        }
        OfficeTheme.drawStormoSpiral(ctx, in: CGRect(x: r.midX - 17, y: r.maxY - 62, width: 34, height: 34), alpha: 0.16)
        FurnitureArt.lobbyKitchen(ctx, plan)
        FurnitureArt.lobbyLounge(ctx, plan)
        let entry = plan.entrance
        Art.vgradient(ctx, entry, Art.color("#514c44"), Art.color("#2d2e31"))
        for direction: CGFloat in [-1, 1] {
            let hinge = CGPoint(x: entry.midX + direction * (entry.width / 2 - 2), y: entry.minY)
            let tip = CGPoint(x: hinge.x - direction * 13, y: hinge.y - 36)
            Art.line(ctx, hinge, tip, Art.color(OfficeTheme.glassMullion), width: 5)
            Art.line(ctx, hinge, tip, Art.color(OfficeTheme.glassTint, 0.38), width: 2.5)
            Art.circle(ctx, hinge, 2.5, Art.color("#a28a69"))
        }
        let mat = CGRect(x: entry.midX - 31, y: entry.minY - 17, width: 62, height: 15)
        Art.fill(ctx, mat, Art.color("#28272a"), radius: 1)
        Art.stroke(ctx, mat, Art.color("#766551"), width: 0.8, radius: 1)
        let welcome = Art.attributed("WELCOME", Art.font(7, mono: true), Art.nsColor(ink2), kern: 1.2)
        Art.text(welcome, at: CGPoint(x: mat.midX - welcome.size().width / 2, y: mat.midY - welcome.size().height / 2))
        FurnitureArt.plant(ctx, CGRect(x: r.minX + 10, y: r.maxY - 48, width: 30, height: 30), variant: 0)
        FurnitureArt.plant(ctx, CGRect(x: r.maxX - 40, y: r.maxY - 48, width: 30, height: 30), variant: 1)
    }

    // MARK: Workstations

    static func workstation(_ ctx: CGContext, _ ws: FloorPlan.Workstation, agent: FleetAgent?, look: OfficeLook) {
        let o = ws.rect.origin
        let deskRect = CGRect(x: o.x + 4, y: o.y, width: 148, height: 62)
        let deskTop = deskTopColor(ws, look: look)
        ctx.saveGState()
        if agent == nil { ctx.setAlpha(0.6) }
        Art.shadowed(ctx, blur: 18, offset: CGSize(width: 0, height: 6), alpha: 0.5) {
            Art.vgradient(ctx, deskRect, Art.mix(deskTop, "#ffffff", 0.08), Art.color(deskTop), radius: 5)
        }
        Art.fill(ctx, CGRect(x: deskRect.minX, y: deskRect.maxY - 3, width: deskRect.width, height: 3), Art.color("#000000", 0.25))
        let desk = agent.map { look.desk(for: $0) }
        for m in OfficeGeometry.monitors(ws, count: desk?.apps.count ?? 1) {
            ctx.saveGState()
            ctx.translateBy(x: m.rect.midX, y: m.rect.midY)
            ctx.rotate(by: m.angle)
            let local = CGRect(center: .zero, size: m.rect.size)
            Art.fill(ctx, CGRect(x: -7, y: local.maxY + 2, width: 14, height: 4), Art.color("#3b4b5c"), radius: 2)
            Art.fill(ctx, local, Art.color("#0b1117"), radius: 4)
            Art.stroke(ctx, local.insetBy(dx: -0.75, dy: -0.75), Art.color("#3b4b5c"), width: 1.5, radius: 4)
            ctx.restoreGState()
        }
        let kbd = CGRect(x: o.x + 78 - 17, y: deskRect.maxY - 15, width: 34, height: 8)
        Art.fill(ctx, kbd, Art.color("#1c2630"), radius: 2)
        Art.stroke(ctx, kbd, Art.color("#3b4b5c"), width: 1, radius: 2)
        let mouse = CGRect(x: o.x + 100, y: deskRect.maxY - 15, width: 5, height: 7)
        Art.fill(ctx, mouse, Art.color("#1c2630"), radius: 2.5)
        if let desk {
            for (i, p) in desk.props.enumerated() { prop(ctx, p, slot: i, desk: deskRect, hue: look.hue(unit: ws.unit)) }
            side(ctx, desk.side, ws: ws.rect, hue: look.hue(unit: ws.unit))
        }
        if let agent {
            let t = Art.attributed(agent.name.uppercased(), Art.font(9.5, weight: .semibold, mono: true), Art.nsColor(ink3), kern: 1.1)
            let s = t.size()
            let plaque = CGRect(x: o.x + 78 - s.width / 2 - 6, y: deskRect.maxY + 10 - s.height - 2, width: s.width + 12, height: s.height + 2)
            Art.fill(ctx, plaque, Art.color("#0d141c"), radius: 3)
            Art.stroke(ctx, plaque, Art.color(line), width: 1, radius: 3)
            Art.text(t, at: CGPoint(x: plaque.minX + 6, y: plaque.minY + 1))
        }
        ctx.restoreGState()
    }

    static func deskTopColor(_ ws: FloorPlan.Workstation, look: OfficeLook) -> String {
        guard ws.office != nil else { return "#3a4756" }
        switch look.floor(unit: ws.unit) {
        case "wood": return "#4c3b2c"
        case "carpet": return "#364352"
        case "concrete": return "#4a4540"
        case "library": return "#41382b"
        default: return "#3a4756"
        }
    }

    /// The six prop slots around the monitors and keyboard (top-left of the prop).
    static func slot(_ i: Int, size: CGSize, desk: CGRect) -> CGPoint {
        switch i {
        case 0: CGPoint(x: desk.minX + 7, y: desk.minY + 6)
        case 1: CGPoint(x: desk.maxX - 7 - size.width, y: desk.minY + 6)
        case 2: CGPoint(x: desk.minX + 9, y: desk.maxY - 7 - size.height)
        case 3: CGPoint(x: desk.maxX - 9 - size.width, y: desk.maxY - 7 - size.height)
        case 4: CGPoint(x: desk.minX + 30, y: desk.maxY - 6 - size.height)
        default: CGPoint(x: desk.maxX - 30 - size.width, y: desk.minY + 40)
        }
    }

    static func prop(_ ctx: CGContext, _ name: String, slot i: Int, desk: CGRect, hue: String) {
        let sizes: [String: CGSize] = [
            "folders": .init(width: 14, height: 20), "ticket": .init(width: 22, height: 10), "id-card": .init(width: 11, height: 15),
            "headset": .init(width: 18, height: 12), "phone": .init(width: 17, height: 13), "globe": .init(width: 15, height: 15),
            "stamp": .init(width: 9, height: 9), "laptop": .init(width: 26, height: 17), "duck": .init(width: 11, height: 11),
            "notes": .init(width: 11, height: 11), "mug": .init(width: 10, height: 10), "tablet": .init(width: 24, height: 16),
            "camera": .init(width: 17, height: 11), "swatches": .init(width: 14, height: 18), "books": .init(width: 18, height: 14),
            "chart": .init(width: 15, height: 19), "magnifier": .init(width: 13, height: 13), "notebook": .init(width: 14, height: 18),
            "lamp": .init(width: 13, height: 13), "plant": .init(width: 12, height: 12), "photo": .init(width: 12, height: 10),
        ]
        let size = sizes[name] ?? CGSize(width: 10, height: 10)
        let r = CGRect(origin: slot(i, size: size, desk: desk), size: size)
        let c = CGPoint(x: r.midX, y: r.midY)
        func rotated(_ deg: CGFloat, _ draw: () -> Void) {
            ctx.saveGState()
            ctx.translateBy(x: c.x, y: c.y)
            ctx.rotate(by: deg * .pi / 180)
            ctx.translateBy(x: -c.x, y: -c.y)
            draw()
            ctx.restoreGState()
        }
        switch name {
        case "folders":
            for (k, col) in ["#60a5fa", "#fbbf24", "#60a5fa", "#fbbf24"].enumerated() {
                Art.fill(ctx, CGRect(x: r.minX, y: r.minY + CGFloat(k) * 5, width: r.width, height: 4), Art.color(col), radius: 1)
            }
        case "ticket":
            rotated(-12) {
                Art.fill(ctx, r, Art.color("#f1f5f9"), radius: 1)
                Art.fill(ctx, CGRect(x: r.minX, y: r.minY, width: 4, height: r.height), Art.color("#2563eb"))
                Art.line(ctx, CGPoint(x: r.minX + r.width * 0.69, y: r.minY), CGPoint(x: r.minX + r.width * 0.69, y: r.maxY), Art.color("#94a3b8"), width: 0.6, dash: [1, 1])
            }
        case "id-card":
            rotated(8) {
                Art.fill(ctx, r, Art.color("#1e3a8a"), radius: 2)
                Art.circle(ctx, CGPoint(x: r.midX, y: r.minY + r.height * 0.42), 2.2, Art.color("#fbbf24"))
            }
        case "headset":
            ctx.setStrokeColor(Art.color("#0f172a"))
            ctx.setLineWidth(3)
            ctx.addArc(center: CGPoint(x: r.midX, y: r.maxY), radius: r.width / 2 - 1, startAngle: .pi, endAngle: 0, clockwise: false)
            ctx.strokePath()
            Art.fill(ctx, CGRect(x: r.minX - 4, y: r.maxY - 4, width: 6, height: 7), Art.color("#1e293b"), radius: 3)
            Art.fill(ctx, CGRect(x: r.maxX - 2, y: r.maxY - 4, width: 6, height: 7), Art.color("#1e293b"), radius: 3)
        case "phone":
            Art.fill(ctx, CGRect(x: r.minX + 1, y: r.minY - 3, width: r.width - 2, height: 4), Art.color("#0b1117"), radius: 2)
            Art.fill(ctx, r, Art.color("#1f2937"), radius: 3)
            for k in 0..<3 { for j in 0..<2 { Art.circle(ctx, CGPoint(x: r.minX + 5 + CGFloat(k) * 4, y: r.minY + 6 + CGFloat(j) * 3), 0.8, Art.color("#64748b")) } }
        case "globe":
            Art.circle(ctx, c, 9.5, Art.color("#a16207"))
            Art.circle(ctx, c, 7.5, Art.color("#2563eb"))
            Art.circle(ctx, CGPoint(x: r.minX + r.width * 0.35, y: r.minY + r.height * 0.4), 3, Art.color("#4ade80"))
            Art.circle(ctx, CGPoint(x: r.minX + r.width * 0.66, y: r.minY + r.height * 0.66), 2.5, Art.color("#4ade80"))
        case "stamp":
            Art.circle(ctx, c, 6.5, Art.color("#7f1d1d"))
            Art.circle(ctx, c, 4.5, Art.color("#dc2626"))
        case "laptop":
            Art.fill(ctx, r, Art.color("#cbd5e1"), radius: 2)
            Art.fill(ctx, CGRect(x: r.minX, y: r.minY, width: r.width, height: r.height * 0.45), Art.color("#94a3b8"), radius: 2)
            Art.fill(ctx, CGRect(x: r.minX + 3, y: r.minY + 2, width: r.width - 6, height: 5), Art.color("#1e293b"))
        case "duck":
            Art.circle(ctx, c, 5.5, Art.color("#facc15"))
            Art.fill(ctx, CGRect(x: r.maxX - 1, y: r.minY + 3, width: 4, height: 3), Art.color("#f97316"), radius: 1.5)
        case "notes":
            rotated(6) { Art.shadowed(ctx, blur: 0, offset: CGSize(width: 1, height: 1), alpha: 0.3) { Art.fill(ctx, r, Art.color("#fde047")) } }
        case "mug":
            ctx.setStrokeColor(Art.color("#e8eef5"))
            ctx.setLineWidth(1.5)
            ctx.addArc(center: CGPoint(x: r.maxX, y: c.y), radius: 2.5, startAngle: -.pi / 2, endAngle: .pi / 2, clockwise: false)
            ctx.strokePath()
            Art.circle(ctx, c, 5, Art.color("#e8eef5"))
            Art.circle(ctx, c, 3, Art.color("#6b4226"))
        case "tablet":
            Art.fill(ctx, r, Art.color("#374151"), radius: 3)
            Art.fill(ctx, r.insetBy(dx: 1, dy: 1), Art.color("#111827"), radius: 2.5)
            Art.line(ctx, CGPoint(x: r.maxX + 3, y: r.minY + 2), CGPoint(x: r.maxX + 7, y: r.maxY + 2), Art.color("#e5e7eb"), width: 2)
        case "camera":
            Art.fill(ctx, r, Art.color("#1f2937"), radius: 2)
            Art.circle(ctx, CGPoint(x: r.minX + r.width * 0.6, y: c.y), 4.5, Art.color("#475569"))
            Art.circle(ctx, CGPoint(x: r.minX + r.width * 0.6, y: c.y), 3, Art.color("#0b1117"))
        case "swatches":
            for (k, col) in ["#fde68a", "#fb7185", "#a78bfa"].enumerated() {
                let fan = CGRect(x: r.minX + CGFloat(2 - k) * 4, y: r.minY, width: 6, height: 18)
                ctx.saveGState()
                ctx.translateBy(x: fan.midX, y: fan.maxY)
                ctx.rotate(by: (-20 + CGFloat(2 - k) * 10) * .pi / 180)
                Art.fill(ctx, CGRect(x: -3, y: -18, width: 6, height: 18), Art.color(col), radius: 2)
                ctx.restoreGState()
            }
        case "books":
            for (k, col) in ["#b45309", "#1d4ed8", "#15803d"].enumerated() {
                Art.fill(ctx, CGRect(x: r.minX, y: r.minY + CGFloat(k) * 4.7, width: r.width, height: 4.6), Art.color(col), radius: 1)
            }
        case "chart":
            rotated(-6) {
                Art.fill(ctx, r, Art.color("#f1f5f9"))
                for (k, h) in [4.0, 7.0, 10.0].enumerated() {
                    Art.fill(ctx, CGRect(x: r.minX + 3 + CGFloat(k) * 3.5, y: r.maxY - 3 - h, width: 2.4, height: h), Art.color("#f59e0b"))
                }
            }
        case "magnifier":
            Art.line(ctx, CGPoint(x: r.maxX - 3, y: r.maxY - 3), CGPoint(x: r.maxX + 2, y: r.maxY + 2), Art.color("#78350f"), width: 2)
            Art.circle(ctx, CGPoint(x: r.minX + 5.5, y: r.minY + 5.5), 5.5, Art.color("#cbd5e1"))
            Art.circle(ctx, CGPoint(x: r.minX + 5.5, y: r.minY + 5.5), 3.8, Art.color("#93c5fd", 0.35))
        case "notebook":
            Art.fill(ctx, r, Art.color("#7c2d12"), radius: 2)
            Art.fill(ctx, CGRect(x: r.minX + 10, y: r.minY, width: 1, height: r.height), Art.color("#111111"))
        case "lamp":
            Art.glow(ctx, center: c, radius: 18, Art.color("#fbbf24", 0.25))
            Art.circle(ctx, c, 6.5, Art.color("#f59e0b"))
            Art.circle(ctx, c, 3, Art.color("#fef3c7"))
        case "plant":
            Art.circle(ctx, c, 6, Art.color("#7c4a2d"))
            Art.circle(ctx, c, 5, Art.color("#15803d"))
            Art.circle(ctx, c, 3, Art.color("#4ade80"))
        case "photo":
            rotated(-5) {
                Art.fill(ctx, r.insetBy(dx: -2, dy: -2), Art.color("#e8eef5"))
                Art.fill(ctx, r, Art.color("#22c55e"))
                Art.fill(ctx, CGRect(x: r.minX, y: r.minY, width: r.width, height: r.height * 0.55), Art.color("#60a5fa"))
            }
        default:
            break
        }
    }

    /// The one floor item beside the desk.
    static func side(_ ctx: CGContext, _ name: String, ws: CGRect, hue: String) {
        let right = ws.maxX + 2
        switch name {
        case "suitcase":
            let r = CGRect(x: right - 18, y: ws.minY + 72, width: 18, height: 26)
            ctx.setStrokeColor(Art.color("#94a3b8"))
            ctx.setLineWidth(2)
            ctx.addPath(CGPath(roundedRect: CGRect(x: r.minX + 5, y: r.minY - 4, width: 8, height: 6), cornerWidth: 3, cornerHeight: 3, transform: nil))
            ctx.strokePath()
            Art.shadowed(ctx) { Art.fill(ctx, r, Art.mix("#1e293b", hue, 0.55), radius: 4) }
            for x in [r.minX + 5, r.minX + 12] { Art.fill(ctx, CGRect(x: x, y: r.minY, width: 1, height: r.height), Art.color("#000000", 0.2)) }
        case "plant":
            plant(ctx, CGRect(x: right - 28, y: ws.minY + 72, width: 28, height: 28))
        case "bin":
            let c = CGPoint(x: right - 7, y: ws.minY + 79)
            Art.circle(ctx, c, 7, Art.color("#334155"))
            Art.circle(ctx, c, 4.5, Art.color("#0b1117"))
        case "ring-light":
            let c = CGPoint(x: right - 13, y: ws.minY + 85)
            ctx.saveGState()
            ctx.setShadow(offset: .zero, blur: 14, color: Art.color("#ffffff", 0.67))
            ctx.setStrokeColor(Art.color("#f8fafc"))
            ctx.setLineWidth(3)
            ctx.strokeEllipse(in: CGRect(center: c, size: CGSize(width: 23, height: 23)))
            ctx.restoreGState()
        case "shelf":
            let r = CGRect(x: right - 14, y: ws.minY + 66, width: 14, height: 44)
            Art.stroke(ctx, r.insetBy(dx: -2, dy: -2), Art.color("#4a3524"), width: 2, radius: 3)
            books(ctx, r, horizontal: false)
        case "whiteboard":
            let r = CGRect(x: right - 6, y: ws.minY + 64, width: 6, height: 46)
            Art.stroke(ctx, r.insetBy(dx: -2, dy: -2), Art.color("#475569"), width: 2)
            Art.fill(ctx, r, Art.color("#e2e8f0"))
        default:
            break
        }
    }
}

/// Positions shared by the building texture and the nodes drawn over it.
enum OfficeGeometry {
    struct Monitor {
        var rect: CGRect
        var angle: CGFloat
    }

    /// The monitors on a desk: one 58×34, or two 44×30 angled toward the chair.
    static func monitors(_ ws: FloorPlan.Workstation, count: Int) -> [Monitor] {
        let cx = ws.rect.minX + 78, top = ws.rect.minY + 5
        if count < 2 {
            return [Monitor(rect: CGRect(x: cx - 29, y: top, width: 58, height: 34), angle: 0)]
        }
        return [Monitor(rect: CGRect(x: cx - 45.5, y: top, width: 44, height: 30), angle: -7 * .pi / 180),
                Monitor(rect: CGRect(x: cx + 1.5, y: top, width: 44, height: 30), angle: 7 * .pi / 180)]
    }

    /// The chair at rest (its centre is the seat).
    static func chair(_ ws: FloorPlan.Workstation) -> CGRect {
        CGRect(x: ws.rect.minX + 58, y: ws.rect.minY + 70, width: 40, height: 36)
    }

    static func crac(_ plan: FloorPlan) -> CGRect {
        CGRect(x: plan.server.maxX - 40, y: plan.server.minY + plan.server.height * 0.46, width: 30, height: 56)
    }

    /// The rack-mounted units in a rack (the fleet rack holds blades instead).
    static func rackUnits(_ rack: FloorPlan.Rack) -> [CGRect] {
        let r = rack.rect
        switch rack.kind {
        case .net: return (0..<7).map { CGRect(x: r.minX + 6, y: r.minY + 7 + CGFloat($0) * 16, width: r.width - 12, height: 12) }
        case .ups: return (0..<5).map { CGRect(x: r.minX + 6, y: r.minY + 7 + CGFloat($0) * 16, width: r.width - 12, height: 12) }
        case .core: return (0..<6).map { CGRect(x: r.minX + 10, y: r.minY + 10 + CGFloat($0) * 19, width: r.width - 20, height: 14) }
        case .fleet: return []
        }
    }

    /// The LEDs on a unit: 4 small lights at its left.
    static func leds(_ unit: CGRect, core: Bool) -> [CGPoint] {
        let step: CGFloat = core ? 8 : 6, start = unit.minX + (core ? 8 : 5.5)
        return (0..<4).map { CGPoint(x: start + CGFloat($0) * step, y: unit.midY) }
    }

    static func rackLabelY(_ rack: FloorPlan.Rack) -> CGFloat {
        switch rack.kind {
        case .core: rack.rect.minY + 10 + 6 * 19 + 22
        case .fleet: rack.rect.maxY - 18
        default: rack.rect.maxY - 18
        }
    }

    /// The in-flight slots under the core rack's units.
    static func slots(_ rack: FloorPlan.Rack, count: Int) -> [CGRect] {
        let n = max(1, count), w: CGFloat = 14, gap: CGFloat = 6
        let total = CGFloat(n) * w + CGFloat(n - 1) * gap
        let y = rack.rect.minY + 10 + 6 * 19 + 6
        return (0..<n).map { CGRect(x: rack.rect.midX - total / 2 + CGFloat($0) * (w + gap), y: y, width: w, height: 6) }
    }

    /// One blade per agent container in the fleet rack.
    static func blades(_ rack: FloorPlan.Rack, count: Int) -> [CGRect] {
        (0..<count).map { CGRect(x: rack.rect.minX + 6, y: rack.rect.minY + 8 + CGFloat($0) * 18, width: rack.rect.width - 12, height: 14) }
    }
}
