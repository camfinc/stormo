import AppKit
import SpriteKit
import StormoKit

enum StudioArt {
    static let wallColor = "#2d241e"
    static let wallFaceHeight: CGFloat = 44

    static func texture(_ input: BuildingArt.Input) -> SKTexture {
        let plan = input.plan
        return Art.texture(plan.size) { ctx in
            let shell = CGRect(origin: .zero, size: plan.size)
            Art.fill(ctx, shell, Art.color(wallColor))
            bevel(ctx, shell)
            for hall in plan.halls.values {
                slabs(ctx, hall, width: hall.width / 2, height: 48, server: false)
                Art.stroke(ctx, hall.insetBy(dx: 2, dy: 1), Art.color("#997955", 0.55), width: 0.8)
            }
            for office in plan.offices { room(ctx, office, input.look) }
            lobby(ctx, plan)
            serverRoom(ctx, plan)
            for zone in plan.zones {
                StudioFurnitureArt.zone(ctx, zone, hue: input.look.hue(unit: zone.unit), floor: input.look.floor(unit: zone.unit))
            }
            for ws in plan.workstations {
                StudioFurnitureArt.workstation(ctx, ws, agent: ws.agent.flatMap { input.agents[$0] }, look: input.look)
            }
        }
    }

    private static func bevel(_ ctx: CGContext, _ r: CGRect) {
        for edge in [CGRectEdge.minYEdge, .minXEdge] {
            Art.fill(ctx, r.divided(atDistance: 1.5, from: edge).slice, Art.color("#4e4036"))
        }
    }

    private static func slabs(_ ctx: CGContext, _ r: CGRect, width: CGFloat, height: CGFloat, server: Bool) {
        Art.fill(ctx, r, Art.color(server ? "#181c22" : "#292724"))
        for (row, y) in stride(from: r.minY, to: r.maxY, by: height).enumerated() {
            for (col, x) in stride(from: r.minX, to: r.maxX, by: width).enumerated() {
                let tile = CGRect(x: x, y: y, width: width, height: height).intersection(r).insetBy(dx: 0.4, dy: 0.4)
                guard !tile.isEmpty else { continue }
                let base = server ? "#22272f" : ((row + col).isMultiple(of: 2) ? "#363330" : "#3e3a36")
                Art.vgradient(ctx, tile, Art.mix(base, "#b2a99d", 0.045), Art.color(base))
            }
        }
    }

    // Jittered cells keep material detail stable across redraws and camera moves.
    private static func scatter(_ ctx: CGContext, _ r: CGRect, step: CGFloat, seed: UInt32,
                                _ mark: (CGPoint, CGFloat) -> Void) {
        ctx.saveGState()
        ctx.clip(to: r)
        for (row, y) in stride(from: r.minY, to: r.maxY, by: step).enumerated() {
            for (col, x) in stride(from: r.minX, to: r.maxX, by: step).enumerated() {
                let key = seed &+ UInt32(truncatingIfNeeded: row * 65537 + col * 7)
                mark(CGPoint(x: x + Art.hashUnit(key) * step, y: y + Art.hashUnit(key &+ 1) * step), Art.hashUnit(key &+ 2))
            }
        }
        ctx.restoreGState()
    }

    private static func northWall(_ ctx: CGContext, _ r: CGRect, height: CGFloat, server: Bool = false) {
        let (wall, floor) = r.divided(atDistance: height, from: .minYEdge)
        Art.vgradient(ctx, wall, Art.color(server ? "#21262f" : "#ede4d2"), Art.color(server ? "#181c22" : "#d3c4a8"))
        if !server {
            let plaster = CGMutablePath()
            scatter(ctx, wall, step: 14, seed: 31) { p, t in
                let radius = 2.5 + t * 4.5
                plaster.addEllipse(in: CGRect(x: p.x - radius, y: p.y - radius, width: radius * 2, height: radius * 2))
            }
            ctx.setFillColor(Art.color("#867355", 0.035))
            ctx.addPath(plaster)
            ctx.fillPath()
        }
        let trim = wall.divided(atDistance: 5, from: .maxYEdge).slice
        Art.fill(ctx, trim, Art.color(server ? "#353b42" : "#8f6a47"))
        Art.fill(ctx, trim.divided(atDistance: 1, from: .minYEdge).slice, Art.color(server ? "#101419" : "#593f29"))
        Art.stroke(ctx, wall, Art.color("#2a1e16"), width: 1)
        Art.vgradient(ctx, floor.divided(atDistance: 20, from: .minYEdge).slice, Art.color("#24160a", 0.28), Art.color("#24160a", 0))
        Art.hgradient(ctx, floor.divided(atDistance: 14, from: .minXEdge).slice, Art.color("#24160a", 0.2), Art.color("#24160a", 0))
        bevel(ctx, r.insetBy(dx: -2, dy: -2))
        Art.stroke(ctx, r, Art.color("#17110d"), width: 1)
    }

    @discardableResult
    private static func header(_ ctx: CGContext, _ room: CGRect, _ name: String, maxWidth: CGFloat) -> CGRect {
        let title = Art.attributed(name.uppercased(), Art.font(10.5), Art.nsColor("#f6f0e6"), kern: 1.1)
        let size = title.size()
        let pill = CGRect(x: room.minX + 14, y: room.minY + 11, width: min(maxWidth, size.width + 20), height: 21)
        Art.fill(ctx, pill, Art.color("#27221d", 0.88), radius: 10)
        Art.stroke(ctx, pill, Art.color("#a99278"), width: 0.5, radius: 10)
        ctx.saveGState()
        ctx.translateBy(x: pill.minX + 10, y: pill.midY - size.height / 2)
        ctx.scaleBy(x: min(1, (pill.width - 20) / max(size.width, 1)), y: 1)
        Art.text(title, at: .zero)
        ctx.restoreGState()
        return pill
    }

    private static func room(_ ctx: CGContext, _ o: FloorPlan.Office, _ look: OfficeLook) {
        let r = o.rect, seed = OfficeLook.hash(o.unit.id)
        ctx.saveGState()
        ctx.clip(to: r)
        switch o.floor {
        case "library": parquet(ctx, r, seed)
        case "concrete":
            let light = seed % 2 == 1
            Art.vgradient(ctx, r, Art.color(light ? "#c9baa0" : "#524a42"), Art.color(light ? "#ae9e84" : "#413a34"))
            scatter(ctx, r, step: 64, seed: seed) { p, t in
                wash(ctx, center: p, width: 23 + t * 16, height: 6 + t * 8, color: Art.color("#eee3d1", 0.022))
            }
            if light {
                let speckles = CGMutablePath()
                scatter(ctx, r, step: 9, seed: seed) { p, t in
                    let radius = 0.25 + t * 0.6
                    speckles.addEllipse(in: CGRect(x: p.x - radius, y: p.y - radius, width: radius * 2, height: radius * 2))
                }
                ctx.setFillColor(Art.color("#796e60", 0.24))
                ctx.addPath(speckles)
                ctx.fillPath()
                let seams = CGMutablePath()
                for y in stride(from: r.minY + 90, to: r.maxY, by: 90) {
                    seams.move(to: CGPoint(x: r.minX, y: y))
                    seams.addLine(to: CGPoint(x: r.maxX, y: y))
                }
                ctx.setStrokeColor(Art.color("#81715e", 0.45))
                ctx.setLineWidth(0.7)
                ctx.addPath(seams)
                ctx.strokePath()
            }
        case "carpet":
            Art.fill(ctx, r, Art.color("#3f4246"))
            let vertical = CGMutablePath()
            for x in stride(from: r.minX, to: r.maxX, by: 3) {
                vertical.move(to: CGPoint(x: x, y: r.minY))
                vertical.addLine(to: CGPoint(x: x, y: r.maxY))
            }
            ctx.setStrokeColor(Art.color("#b4a397", 0.15))
            ctx.setLineWidth(0.6)
            ctx.addPath(vertical)
            ctx.strokePath()
            let horizontal = CGMutablePath()
            for y in stride(from: r.minY, to: r.maxY, by: 2.5) {
                horizontal.move(to: CGPoint(x: r.minX, y: y))
                horizontal.addLine(to: CGPoint(x: r.maxX, y: y))
            }
            ctx.saveGState()
            ctx.setStrokeColor(Art.color("#241d1b", 0.26))
            ctx.setLineWidth(0.8)
            ctx.setLineDash(phase: 0, lengths: [2, 1])
            ctx.addPath(horizontal)
            ctx.strokePath()
            ctx.restoreGState()
        default: oak(ctx, r, seed)
        }
        ctx.restoreGState()
        northWall(ctx, r, height: wallFaceHeight)
        let art = CGRect(x: r.maxX - 156, y: r.minY + 6, width: 112, height: 32)
        let pill = header(ctx, r, look.shortName(o.unit.name), maxWidth: art.minX - r.minX - 96)
        for slot in o.windows {
            let vertical = slot.height > slot.width
            let count = max(1, Int((max(slot.width, slot.height) / 64).rounded()))
            for i in 0..<count {
                let w = vertical ? slot.width : slot.width / CGFloat(count)
                let h = vertical ? slot.height / CGFloat(count) : slot.height
                casement(ctx, CGRect(x: slot.minX + (vertical ? 0 : CGFloat(i) * w),
                                     y: slot.minY + (vertical ? CGFloat(i) * h : 0), width: w, height: h))
            }
        }
        if o.row == 0 {
            let w = min(106, art.minX - pill.maxX - 20)
            casement(ctx, CGRect(x: (pill.maxX + art.minX - w) / 2, y: r.minY + 4, width: w, height: 32))
        }
        StudioFurnitureArt.wallArt(ctx, o.wall, wallRect: art, hue: o.hue)
        StudioFurnitureArt.plant(ctx, CGRect(x: r.maxX - 38, y: r.minY + wallFaceHeight + 6, width: 28, height: 28), variant: Int(seed))
        doorway(ctx, o.door, towardLeft: o.side == .left)
    }

    private static func oak(_ ctx: CGContext, _ r: CGRect, _ seed: UInt32) {
        let tones = ["#ca985f", "#bc8a51", "#d6a66f", "#b28048"].map { Art.color($0) }
        Art.fill(ctx, r, Art.color("#7d5630"))
        for (row, y) in stride(from: r.minY, to: r.maxY, by: 16).enumerated() {
            let start = r.minX - CGFloat((row * 41) % 107)
            for (col, x) in stride(from: start, to: r.maxX, by: 107).enumerated() {
                let key = seed &+ UInt32(truncatingIfNeeded: row * 7919 + col * 11)
                let board = CGRect(x: x, y: y, width: 107, height: 16)
                Art.fill(ctx, board.insetBy(dx: 0.35, dy: 0.35), tones[min(3, Int(Art.hashUnit(key) * 4))])
                for i: UInt32 in 1...3 {
                    let t = Art.hashUnit(key &+ i)
                    let p = CGPoint(x: x + 2 + t * 28, y: y + 2 + Art.hashUnit(key &+ i &+ 3) * 11)
                    Art.line(ctx, p, CGPoint(x: p.x + 35 + t * 35, y: p.y + 0.7), Art.color("#714824", 0.19), width: 0.5)
                }
            }
        }
    }

    private static func parquet(_ ctx: CGContext, _ r: CGRect, _ seed: UInt32) {
        Art.fill(ctx, r, Art.color("#59391f"))
        ctx.saveGState()
        ctx.translateBy(x: r.midX, y: r.midY)
        ctx.rotate(by: .pi / 4)
        let extent = (r.width + r.height) / sqrt(8.0) + 48
        let tones = ["#955c34", "#7d4a28", "#a5673c"].map { Art.color($0) }
        let tonePaths = [CGMutablePath(), CGMutablePath(), CGMutablePath()]
        // Each staircase pairs a horizontal stave with an upright at its end.
        // The next parallel staircase begins two stave lengths away.
        for row in -Int(ceil(extent / 9))...Int(ceil(extent / 9)) {
            let y = CGFloat(row * 9)
            let offset = CGFloat((row * -9) % 72)
            for (col, x) in stride(from: floor(-extent / 72) * 72 + offset - 72, through: extent, by: 72).enumerated() {
                let key = seed &+ UInt32(truncatingIfNeeded: row * 7919 + col * 3)
                for (i, stave) in [CGRect(x: x, y: y, width: 36, height: 9),
                                   CGRect(x: x + 36, y: y, width: 9, height: 36)].enumerated() {
                    let index = min(2, Int(Art.hashUnit(key &+ UInt32(i)) * 3))
                    tonePaths[index].addRect(stave.insetBy(dx: 0.3, dy: 0.3))
                }
            }
        }
        for (color, path) in zip(tones, tonePaths) {
            ctx.setFillColor(color)
            ctx.addPath(path)
            ctx.fillPath()
        }
        ctx.restoreGState()
        wash(ctx, center: CGPoint(x: r.midX, y: r.midY), width: r.width * 0.6, height: r.height * 0.45, color: Art.color("#ffe1b0", 0.13))
    }

    private static func casement(_ ctx: CGContext, _ r: CGRect) {
        Art.fill(ctx, r, Art.color("#8a5e39"))
        Art.stroke(ctx, r, Art.color("#2b1e15"), width: 1)
        let inner = r.insetBy(dx: 2, dy: 2)
        Art.vgradient(ctx, inner, Art.color("#fff3d1"), Art.color("#f5d896"))
        for bar in [CGRect(x: r.midX - 0.85, y: inner.minY, width: 1.7, height: inner.height),
                    CGRect(x: inner.minX, y: r.midY - 0.85, width: inner.width, height: 1.7)] {
            Art.fill(ctx, bar, Art.color("#8a5e39"))
        }
        Art.stroke(ctx, inner, Art.color("#684b30"), width: 0.6)
    }

    private static func doorway(_ ctx: CGContext, _ r: CGRect, towardLeft: Bool) {
        Art.hgradient(ctx, r, Art.color("#8c8071"), Art.color("#b7ab92"))
        for edge in [CGRectEdge.minYEdge, .maxYEdge] {
            Art.fill(ctx, r.divided(atDistance: 2.5, from: edge).slice, Art.color("#7a5434"))
        }
        let p = CGPoint(x: towardLeft ? r.minX : r.maxX, y: r.minY + 2)
        Art.line(ctx, p, CGPoint(x: p.x + (towardLeft ? -54 : 54), y: p.y), Art.color("#4a3324", 0.16), width: 3)
        ctx.saveGState()
        ctx.setStrokeColor(Art.color("#463a2c", 0.16))
        ctx.setLineWidth(1)
        ctx.addArc(center: p, radius: 54, startAngle: towardLeft ? .pi : 0, endAngle: .pi / 2, clockwise: towardLeft)
        ctx.strokePath()
        ctx.restoreGState()
    }

    private static func lobby(_ ctx: CGContext, _ plan: FloorPlan) {
        let r = plan.lobby
        Art.fill(ctx, r, Art.color("#e5dbc6"))
        let chips = ["#a7865c", "#80634a", "#5b554f", "#fff6e1"].map { Art.color($0, 0.44) }
        let chipPaths = (0..<chips.count).map { _ in CGMutablePath() }
        scatter(ctx, r, step: 5.5, seed: 197) { p, t in
            let path = chipPaths[min(3, Int(t * 4))]
            path.move(to: p)
            path.addLine(to: CGPoint(x: p.x + 0.6 + t, y: p.y - 0.4))
            path.addLine(to: CGPoint(x: p.x + t, y: p.y + 0.45 + t))
            path.closeSubpath()
        }
        for (color, path) in zip(chips, chipPaths) {
            ctx.setFillColor(color)
            ctx.addPath(path)
            ctx.fillPath()
        }
        let lobbyWallH = max(wallFaceHeight, (plan.clocks.map(\.maxY).max() ?? r.minY) - r.minY + 8)
        northWall(ctx, r, height: min(lobbyWallH, plan.fridge.minY - r.minY - 2))
        header(ctx, r, "LOBBY", maxWidth: r.width - 28)
        for clock in plan.clocks {
            Art.fill(ctx, clock, Art.color("#564638"), radius: 3)
        }
        for (side, door) in plan.lobbyDoors { doorway(ctx, door, towardLeft: side == .right) }
        let top = plan.counter.maxY + 14, bottom = plan.sofa.minY - 14
        if bottom - top >= 52 {
            let gap = CGRect(x: r.minX, y: top, width: r.width, height: bottom - top)
            if !plan.workstations.contains(where: { $0.office == nil && $0.rect.intersects(gap) }) {
                let d = min(56, gap.height)
                let ring = CGRect(center: CGPoint(x: r.midX, y: gap.midY), size: CGSize(width: d, height: d))
                ctx.setStrokeColor(Art.color("#b7ac97"))
                ctx.setLineWidth(0.8)
                ctx.strokeEllipse(in: ring)
                OfficeTheme.drawStormoSpiral(ctx, in: ring, alpha: 0.78)
            }
        }
        StudioFurnitureArt.lobbyKitchen(ctx, plan)
        StudioFurnitureArt.lobbyLounge(ctx, plan)
        let entry = plan.entrance
        Art.vgradient(ctx, entry, Art.color("#b2a590"), Art.color("#8a7d68"))
        for sign: CGFloat in [-1, 1] {
            let hinge = CGPoint(x: entry.midX + sign * (entry.width / 2 - 2), y: entry.minY)
            let tip = CGPoint(x: hinge.x - sign * 14, y: hinge.y - 38)
            Art.line(ctx, hinge, tip, Art.color("#573a26"), width: 6)
            Art.line(ctx, hinge, tip, Art.color("#b98b56"), width: 3.5)
            Art.circle(ctx, tip, 1.8, Art.color("#d6b279"))
        }
        let mat = CGRect(x: entry.midX - 31, y: entry.minY - 17, width: 62, height: 15)
        Art.fill(ctx, mat, Art.color("#453d33"), radius: 1)
        Art.stroke(ctx, mat, Art.color("#9d896c"), width: 1, radius: 1)
        let welcome = Art.attributed("WELCOME", Art.font(7), Art.nsColor("#efe4ce"), kern: 1.4)
        Art.text(welcome, at: CGPoint(x: mat.midX - welcome.size().width / 2, y: mat.midY - welcome.size().height / 2))
        for (variant, x) in [r.minX + 10, r.maxX - 40].enumerated() {
            StudioFurnitureArt.plant(ctx, CGRect(x: x, y: r.maxY - 48, width: 30, height: 30), variant: variant)
        }
    }

    private static func glass(_ ctx: CGContext, _ r: CGRect, vertical: Bool) {
        let length = vertical ? r.height : r.width
        let count = max(1, Int((length / 54).rounded()))
        let bronze = Art.color("#504438")
        for i in 0..<count {
            let w = vertical ? r.width : length / CGFloat(count)
            let h = vertical ? length / CGFloat(count) : r.height
            let pane = CGRect(x: r.minX + (vertical ? 0 : CGFloat(i) * w),
                              y: r.minY + (vertical ? CGFloat(i) * h : 0), width: w, height: h)
            Art.vgradient(ctx, pane, Art.color("#7dd3fc", 0.35), Art.color("#7dd3fc", 0.12))
            Art.stroke(ctx, pane, bronze, width: 1.4)
            let a = CGPoint(x: pane.minX + 2, y: pane.midY + h * 0.22)
            let b = CGPoint(x: pane.minX + min(w - 2, 16), y: pane.midY - h * 0.22)
            Art.line(ctx, a, b, Art.color("#ecfaff", 0.57), width: 1)
        }
    }

    private static func serverRoom(_ ctx: CGContext, _ plan: FloorPlan) {
        let r = plan.server
        slabs(ctx, r, width: 33, height: 33, server: true)
        northWall(ctx, r, height: wallFaceHeight, server: true)
        header(ctx, r, "SERVER ROOM", maxWidth: r.width - 28)
        let tray = CGRect(x: r.minX + 22, y: r.minY + 49, width: r.width - 44, height: 7)
        Art.vgradient(ctx, tray, Art.color("#a19c90"), Art.color("#514f4c"), radius: 1)
        Art.line(ctx, CGPoint(x: tray.minX + 3, y: tray.midY), CGPoint(x: tray.maxX - 3, y: tray.midY),
                 Art.color("#282b30"), width: 2.5, dash: [7, 2])
        // A low reflection catches the polished tiles beneath the graphite cabinets.
        wash(ctx, center: CGPoint(x: plan.coreRack.midX, y: plan.coreRack.maxY + 2),
             width: 84, height: 27, color: Art.color("#76c9c7", 0.14))
        for rack in plan.racks { rackFrame(ctx, rack) }
        let crac = OfficeGeometry.crac(plan)
        Art.box25D(ctx, crac, top: Art.color("#788084"), front: Art.color("#464c50"), edgeHeight: 6, radius: 3)
        for i in 0..<6 {
            let y = crac.maxY - 11 - CGFloat(i * 2)
            Art.line(ctx, CGPoint(x: crac.minX + 4, y: y), CGPoint(x: crac.maxX - 4, y: y), Art.color("#303439"), width: 1)
        }
        let bottle = CGRect(x: r.minX + 14, y: r.maxY - 43, width: 8, height: 15)
        Art.fill(ctx, bottle.offsetBy(dx: 0, dy: -3).insetBy(dx: 2, dy: 0), Art.color("#c0b4a2"), radius: 1)
        Art.hgradient(ctx, bottle, Art.color("#bd5847"), Art.color("#672c27"), radius: 3)
        for x in [r.minX - 5, r.maxX - 5] {
            glass(ctx, CGRect(x: x, y: r.minY, width: 10, height: r.height), vertical: true)
        }
        let door = plan.serverDoor
        for (a, b) in [(r.minX, door.minX), (door.maxX, r.maxX)] {
            glass(ctx, CGRect(x: a, y: door.maxY - 23, width: b - a, height: 23), vertical: false)
        }
        Art.vgradient(ctx, door, Art.color("#857563"), Art.color("#565048"))
        glass(ctx, CGRect(x: door.minX, y: door.minY - 27, width: 6, height: 29), vertical: true)
        let dock = plan.dock
        Art.circle(ctx, dock, 17, Art.color("#1b3639"))
        Art.glow(ctx, center: dock, radius: 25, Art.color("#2dd4bf", 0.6))
        for radius: CGFloat in [13, 17] {
            ctx.setStrokeColor(Art.color(radius == 17 ? "#72f5ea" : "#2dd4bf"))
            ctx.setLineWidth(radius == 17 ? 1.8 : 0.85)
            ctx.strokeEllipse(in: CGRect(x: dock.x - radius, y: dock.y - radius, width: radius * 2, height: radius * 2))
        }
    }

    private static func rackFrame(_ ctx: CGContext, _ rack: FloorPlan.Rack) {
        let r = rack.rect
        let tower = CGRect(x: r.minX, y: r.minY - 6, width: r.width, height: r.height + 6)
        Art.box25D(ctx, tower, top: Art.color("#51565a"), front: Art.color("#343a40"), edgeHeight: r.height, radius: 2)
        Art.fill(ctx, r.insetBy(dx: 3, dy: 2), Art.color("#20242b"), radius: 1)
        for unit in OfficeGeometry.rackUnits(rack) {
            Art.vgradient(ctx, unit, Art.color("#303840"), Art.color("#14191e"), radius: 1)
            let leds = OfficeGeometry.leds(unit, core: rack.kind == .core)
            for p in leds { Art.circle(ctx, p, 1.9, Art.color("#12181a")) }
            if let last = leds.last {
                Art.line(ctx, CGPoint(x: last.x + 3, y: unit.midY), CGPoint(x: unit.maxX - 2, y: unit.midY),
                         Art.color("#445158"), width: 2, dash: [1, 2])
            }
        }
        // The scene fits the live slot and blade nodes into these open bays.
        let label: String = switch rack.kind {
        case .core: "SWARM CORE"
        case .fleet: "AGENTS"
        case .net: "NET"
        case .ups: "UPS"
        }
        let y = OfficeGeometry.rackLabelY(rack)
        let title = Art.attributed(label, Art.font(rack.kind == .core ? 10 : 8, mono: true), Art.nsColor("#b8d3d1"), kern: 1)
        if rack.kind == .core {
            OfficeTheme.drawStormoSpiral(ctx, in: CGRect(x: r.midX - 6, y: y - 12, width: 12, height: 12), alpha: 0.86)
        }
        Art.text(title, at: CGPoint(x: r.midX - title.size().width / 2, y: y))
    }

    private static func wash(_ ctx: CGContext, center: CGPoint, width: CGFloat, height: CGFloat, color: CGColor) {
        ctx.saveGState()
        ctx.translateBy(x: center.x, y: center.y)
        ctx.scaleBy(x: width, y: height)
        Art.glow(ctx, center: .zero, radius: 1, color)
        ctx.restoreGState()
    }

    static func daylightTexture(plan: FloorPlan, hour: Int) -> SKTexture {
        let day = (6..<19).contains(hour)
        let golden = hour < 8 || hour >= 16
        let hex = day ? (golden ? "#ffc878" : "#ffe29e") : "#8ab4f8"
        return Art.texture(plan.size) { ctx in
            for office in plan.offices {
                let floor = office.rect.divided(atDistance: wallFaceHeight, from: .minYEdge).remainder
                for w in office.windows {
                    let vertical = w.height > w.width
                    let fromLowEdge = vertical ? w.midX < floor.midX : w.midY < floor.midY
                    let depth = min(day ? 180 : 62, (vertical ? floor.width : floor.height) * 0.65)
                    let breadth = min((vertical ? w.height : w.width) * 0.52,
                                      (vertical ? floor.height : floor.width) / 2)
                    // Tangent to the perimeter; every wash reaches zero before the adjoining wall.
                    let center: CGPoint
                    if vertical {
                        center = CGPoint(x: fromLowEdge ? floor.minX + depth / 2 : floor.maxX - depth / 2,
                                         y: min(max(w.midY, floor.minY + breadth), floor.maxY - breadth))
                    } else {
                        center = CGPoint(x: min(max(w.midX, floor.minX + breadth), floor.maxX - breadth),
                                         y: fromLowEdge ? floor.minY + depth / 2 : floor.maxY - depth / 2)
                    }
                    let width = vertical ? depth / 2 : breadth, height = vertical ? breadth : depth / 2
                    wash(ctx, center: center, width: width, height: height, color: Art.color(hex, day ? 0.19 : 0.07))
                    if day {
                        let shift = depth * (fromLowEdge ? -0.22 : 0.22)
                        let nearGlass = CGPoint(x: center.x + (vertical ? shift : 0),
                                                y: center.y + (vertical ? 0 : shift))
                        wash(ctx, center: nearGlass, width: width * (vertical ? 0.55 : 0.8),
                             height: height * (vertical ? 0.8 : 0.55), color: Art.color(hex, 0.17))
                    }
                }
            }
        }
    }
}
