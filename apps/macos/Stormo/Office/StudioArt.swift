import AppKit
import SpriteKit
import StormoKit

enum StudioArt {
    static let wallColor = "#2d241e"
    static let wallFaceHeight: CGFloat = 92

    static func texture(_ input: BuildingArt.Input) -> SKTexture {
        let plan = input.plan
        return Art.texture(plan.size) { ctx in
            let shell = CGRect(origin: .zero, size: plan.size)
            Art.fill(ctx, shell, Art.color(wallColor))
            cap(ctx, shell.insetBy(dx: 4.5, dy: 4.5))
            for hall in plan.halls.values {
                slabs(ctx, hall, width: hall.width / 2, height: 48, server: false)
                Art.stroke(ctx, hall.insetBy(dx: 2, dy: 1), Art.color("#997955", 0.55), width: 0.8)
            }
            for office in plan.offices { room(ctx, office, input.look, plan) }
            lobby(ctx, plan)
            if plan.hasServerRoom { serverRoom(ctx, plan) }
            StairArt.draw(ctx, plan, ink: .init(tread: Art.color("#cdbd9f"), line: Art.color("#6b4f36"), text: Art.nsColor("#4a3424")))
            for zone in plan.zones {
                StudioFurnitureArt.zone(ctx, zone, hue: input.look.hue(unit: zone.unit), floor: input.look.floor(unit: zone.unit))
            }
            for ws in plan.workstations {
                StudioFurnitureArt.workstation(ctx, ws, agent: ws.agent.flatMap { input.agents[$0] }, look: input.look)
            }
        }
    }

    private static func cap(_ ctx: CGContext, _ r: CGRect) {
        Art.stroke(ctx, r, Art.color("#17110d"), width: 9)
        Art.stroke(ctx, r, Art.color("#2a1e16"), width: 7)
        let lip = r.insetBy(dx: -2.5, dy: -2.5)
        Art.stroke(ctx, lip, Art.color("#3e3026"), width: 1.5)
    }

    private static func polygon(_ ctx: CGContext, _ points: [(CGFloat, CGFloat)], _ color: CGColor) {
        guard let first = points.first else { return }
        ctx.beginPath()
        ctx.move(to: CGPoint(x: first.0, y: first.1))
        for (x, y) in points.dropFirst() { ctx.addLine(to: CGPoint(x: x, y: y)) }
        ctx.closePath()
        ctx.setFillColor(color)
        ctx.fillPath()
    }

    /// One height for every office's back wall: the depth the floor plan reserved for it
    /// (OfficeStyle.wallReserve), so neighbouring rooms of one building match.
    static func wallHeight(for office: FloorPlan.Office, plan: FloorPlan) -> CGFloat {
        min(wallFaceHeight, max(44, plan.wallReserve))
    }

    /// The tall windows set into an outer side wall, below the back wall: at most three, with
    /// solid wall between them (not a strip of small panes down the whole room). Shared with the
    /// daylight layer so its beams fall from the same bays.
    static func sideBays(_ slot: CGRect, top: CGFloat) -> [CGRect] {
        let span = slot.maxY - top
        guard span > 30 else { return [] }
        let count = max(1, min(3, Int(span / 110)))
        let pitch = span / CGFloat(count)
        let height = min(pitch - 18, 96)
        return (0..<count).map { i in
            CGRect(x: 0, y: top + CGFloat(i) * pitch + (pitch - height) / 2, width: 15, height: height)
        }
    }

    private static func sideWall(_ ctx: CGContext, _ r: CGRect, height: CGFloat, left: Bool,
                                 width: CGFloat, server: Bool = false) {
        let x = left ? r.minX : r.maxX
        let inner = x + (left ? width : -width)
        let start = r.minY + height, end = r.maxY - width
        polygon(ctx, [(x,r.minY), (inner,start), (inner,end), (x,r.maxY)],
                Art.color(server ? "#333b43" : (left ? "#bdab8c" : "#cdbd9f")))
        polygon(ctx, [(x,r.maxY - 7), (inner,end - 7), (inner,end), (x,r.maxY)],
                Art.color(server ? "#536069" : "#896543"))
        Art.line(ctx, CGPoint(x: x, y: r.minY), CGPoint(x: inner, y: start), Art.color("#34291f", 0.35), width: 1)
        Art.line(ctx, CGPoint(x: inner, y: start), CGPoint(x: inner, y: end), Art.color("#352a22", 0.3), width: 1)
    }

    private static func slabs(_ ctx: CGContext, _ r: CGRect, width: CGFloat, height: CGFloat, server: Bool) {
        ctx.saveGState()
        ctx.clip(to: r)
        Art.fill(ctx, r, Art.color(server ? "#181c22" : "#292724"))
        let stone = [CGMutablePath(), CGMutablePath()]
        let veins = CGMutablePath()
        for (row, y) in stride(from: r.minY, to: r.maxY, by: height).enumerated() {
            let start = r.minX - width + (row.isMultiple(of: 2) ? 0 : width * 0.5)
            for (col, x) in stride(from: start, to: r.maxX, by: width).enumerated() {
                let path = stone[(row + col) % 2]
                path.move(to: CGPoint(x: x + 0.5, y: y))
                path.addLine(to: CGPoint(x: x + width, y: y))
                path.addLine(to: CGPoint(x: x + width + 5, y: y + height - 1))
                path.addLine(to: CGPoint(x: x + 5.5, y: y + height - 1))
                path.closeSubpath()
                if server && (row + col).isMultiple(of: 3) {
                    veins.move(to: CGPoint(x: x + 2, y: y + height * 0.8))
                    veins.addQuadCurve(to: CGPoint(x: x + width - 3, y: y + 10),
                                       control: CGPoint(x: x + width * 0.42, y: y + 13))
                }
            }
        }
        for (path, tint) in zip(stone, server ? ["#282e36", "#242a32"] : ["#363330", "#3e3a36"]) {
            ctx.setFillColor(Art.color(tint))
            ctx.addPath(path)
            ctx.fillPath()
        }
        ctx.addPath(veins)
        ctx.setLineWidth(0.55)
        ctx.setStrokeColor(Art.color("#99a7ac", 0.2))
        ctx.strokePath()
        ctx.restoreGState()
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
        Art.vgradient(ctx, wall, Art.color(server ? "#242933" : "#f2e9d6"), Art.color(server ? "#1b1f27" : "#ddd0b6"))
        if !server {
            let plaster = CGMutablePath()
            scatter(ctx, wall, step: 14, seed: 31) { p, t in
                let radius = 2.5 + t * 4.5
                plaster.addEllipse(in: CGRect(x: p.x - radius, y: p.y - radius, width: radius * 2, height: radius * 2))
            }
            ctx.saveGState()
            ctx.clip(to: wall)
            ctx.setFillColor(Art.color("#867355", 0.035))
            ctx.addPath(plaster)
            ctx.fillPath()
            ctx.restoreGState()
        }
        let trim = wall.divided(atDistance: 7, from: .maxYEdge).slice
        Art.fill(ctx, trim, Art.color(server ? "#353b42" : "#8f6a47"))
        Art.fill(ctx, trim.divided(atDistance: 1, from: .minYEdge).slice, Art.color(server ? "#626973" : "#b28860"))
        Art.stroke(ctx, wall, Art.color("#2a1e16"), width: 1)
        Art.vgradient(ctx, floor.divided(atDistance: 24, from: .minYEdge).slice, Art.color("#24160a", 0.28), Art.color("#24160a", 0))
        Art.hgradient(ctx, floor.divided(atDistance: 14, from: .minXEdge).slice, Art.color("#24160a", 0.2), Art.color("#24160a", 0))
        Art.fill(ctx, trim.divided(atDistance: 1, from: .maxYEdge).slice, Art.color(server ? "#12161d" : "#4c3522"))
        Art.stroke(ctx, r, Art.color("#17110d"), width: 1)
    }

    @discardableResult
    private static func header(_ ctx: CGContext, _ room: CGRect, _ name: String, maxWidth: CGFloat) -> CGRect {
        let title = Art.attributed(name.uppercased(), Art.font(12), Art.nsColor("#f6f0e6"), kern: 1.1)
        let size = title.size()
        let pill = CGRect(x: room.minX + 24, y: room.minY + 12, width: min(maxWidth, size.width + 20), height: 24)
        Art.fill(ctx, pill, Art.color("#27221d", 0.88), radius: 10)
        Art.stroke(ctx, pill, Art.color("#a99278"), width: 0.5, radius: 10)
        ctx.saveGState()
        ctx.translateBy(x: pill.minX + 10, y: pill.midY - size.height / 2)
        ctx.scaleBy(x: min(1, (pill.width - 20) / max(size.width, 1)), y: 1)
        Art.text(title, at: .zero)
        ctx.restoreGState()
        return pill
    }

    // Reserve the same window bays in both the baked architecture and the hourly light layer.
    private static func northWindows(_ office: FloorPlan.Office, height: CGFloat) -> [CGRect] {
        guard office.row == 0 else { return [] }
        let r = office.rect
        let start = r.minX + 34 + min(140, r.width * 0.28)
        let span = r.maxX - 176 - start
        let count = span > 140 ? 3 : 2
        let width = (span - CGFloat(count - 1) * 5) / CGFloat(count)
        return (0..<count).map { i in
            CGRect(x: start + CGFloat(i) * (width + 5), y: r.minY + height * 0.16,
                   width: width, height: height * 0.60)
        }
    }

    private static func room(_ ctx: CGContext, _ o: FloorPlan.Office, _ look: OfficeLook, _ plan: FloorPlan) {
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
        let h = wallHeight(for: o, plan: plan)
        northWall(ctx, r, height: h)
        sideWall(ctx, r, height: h, left: o.side == .left, width: 20)
        let standing = o.wall == "bookshelf" || o.wall == "shelves"
        let artH = standing ? h - 17 : min(56, h - 20)
        let art = CGRect(x: r.maxX - 168, y: r.minY + (standing ? 12 : (h - artH) / 2),
                         width: 112, height: artH)
        header(ctx, r, look.shortName(o.unit.name), maxWidth: min(140, r.width * 0.28))
        for bay in northWindows(o, height: h) { casement(ctx, bay) }
        for slot in o.windows where slot.height > slot.width {
            let left = o.side == .left
            let top = max(slot.minY, r.minY + h + 8)
            ctx.saveGState()
            ctx.translateBy(x: left ? r.minX + 3 : r.maxX - 3, y: top)
            ctx.concatenate(CGAffineTransform(a: left ? 1 : -1, b: -0.48, c: 0, d: 1, tx: 0, ty: 0))
            for bay in sideBays(slot, top: top) {
                casement(ctx, bay.offsetBy(dx: 0, dy: -top))
            }
            ctx.restoreGState()
        }
        if standing {
            Art.fill(ctx, art, Art.color("#5d402d"), radius: 1)
            let tiers = max(1, Int((art.height / 29).rounded()))
            let height = art.height / CGFloat(tiers)
            for i in 0..<tiers {
                let shelf = CGRect(x: art.minX, y: art.minY + CGFloat(i) * height, width: art.width, height: height)
                StudioFurnitureArt.wallArt(ctx, "shelves", wallRect: shelf, hue: o.hue)
            }
        }
        if o.wall != "shelves" { StudioFurnitureArt.wallArt(ctx, o.wall, wallRect: art, hue: o.hue) }
        StudioFurnitureArt.plant(ctx, CGRect(x: r.maxX - 54, y: r.minY + h - 34, width: 34, height: 38), variant: Int(seed))
        cap(ctx, r.insetBy(dx: -3.5, dy: -3.5))
        for slot in o.windows where slot.minY >= r.maxY {
            casement(ctx, slot.insetBy(dx: 1, dy: 1))
        }
        doorway(ctx, o.door, towardLeft: o.side == .left)
    }

    private static func oak(_ ctx: CGContext, _ r: CGRect, _ seed: UInt32) {
        let tones = ["#ca985f", "#bc8a51", "#d6a66f", "#b28048"].map { Art.color($0) }
        Art.fill(ctx, r, Art.color("#7d5630"))
        let boards = tones.map { _ in CGMutablePath() }
        let grain = CGMutablePath()
        for (row, y) in stride(from: r.minY, to: r.maxY, by: 16).enumerated() {
            let start = r.minX - CGFloat((row * 41) % 107)
            for (col, x) in stride(from: start, to: r.maxX, by: 107).enumerated() {
                let key = seed &+ UInt32(truncatingIfNeeded: row * 7919 + col * 11)
                let board = CGRect(x: x, y: y, width: 107, height: 16)
                boards[min(3, Int(Art.hashUnit(key) * 4))].addRect(board.insetBy(dx: 0.35, dy: 0.35))
                for i: UInt32 in 1...3 {
                    let t = Art.hashUnit(key &+ i)
                    let p = CGPoint(x: x + 2 + t * 28, y: y + 2 + Art.hashUnit(key &+ i &+ 3) * 11)
                    grain.move(to: p)
                    grain.addLine(to: CGPoint(x: p.x + 35 + t * 35, y: p.y + 0.7))
                }
            }
        }
        for (tone, path) in zip(tones, boards) {
            ctx.setFillColor(tone)
            ctx.addPath(path)
            ctx.fillPath()
        }
        ctx.setStrokeColor(Art.color("#714824", 0.19))
        ctx.setLineWidth(0.5)
        ctx.addPath(grain)
        ctx.strokePath()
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
        Art.fill(ctx, r.insetBy(dx: -1, dy: -1).offsetBy(dx: 0, dy: 1), Art.color("#634626"))
        Art.fill(ctx, r, Art.color("#8a5e39"))
        Art.stroke(ctx, r, Art.color("#2b1e15"), width: 1)
        let inner = r.insetBy(dx: 2, dy: 2)
        Art.vgradient(ctx, inner, Art.color("#fff5d4"), Art.color("#f5d58c"))
        for bar in [CGRect(x: r.midX - 0.85, y: inner.minY, width: 1.7, height: inner.height),
                    CGRect(x: inner.minX, y: r.midY - 0.85, width: inner.width, height: 1.7)] {
            Art.fill(ctx, bar, Art.color("#8a5e39"))
        }
        Art.stroke(ctx, inner, Art.color("#684b30"), width: 0.6)
        Art.fill(ctx, CGRect(x: r.minX - 1, y: r.maxY, width: r.width + 2, height: 2), Art.color("#b38352"))
    }

    private static func doorway(_ ctx: CGContext, _ r: CGRect, towardLeft: Bool) {
        let opening = r.insetBy(dx: -1, dy: 0)
        let hall = Art.color("#524a41"), floor = Art.color("#ad9778")
        Art.hgradient(ctx, opening, towardLeft ? floor : hall, towardLeft ? hall : floor)
        for edge in [CGRectEdge.minYEdge, .maxYEdge] {
            let jamb = opening.divided(atDistance: 6, from: edge).slice
            Art.vgradient(ctx, jamb, Art.color("#281d15"), Art.color("#5b422d"))
            Art.fill(ctx, jamb.divided(atDistance: 2, from: edge).slice, Art.color("#a67a4b"))
        }
        wash(ctx, center: CGPoint(x: towardLeft ? r.minX : r.maxX, y: r.midY),
             width: 17, height: 26, color: Art.color("#281d17", 0.26))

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
        let lobbyWallH = max(58, min(78, plan.fridge.minY - r.minY - 6))
        northWall(ctx, r, height: lobbyWallH)
        for left in [true, false] { sideWall(ctx, r, height: lobbyWallH, left: left, width: 11) }
        cap(ctx, r.insetBy(dx: -3.5, dy: -3.5))
        header(ctx, r, "LOBBY", maxWidth: r.width - 28)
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
                ctx.strokeEllipse(in: ring.insetBy(dx: 3, dy: 3))
                OfficeTheme.drawStormoSpiral(ctx, in: ring, alpha: 0.78)
            }
        }
        StudioFurnitureArt.lobbyKitchen(ctx, plan)
        StudioFurnitureArt.lobbyLounge(ctx, plan)
        let entry = plan.entrance
        // The way in is on the ground floor; above it the stairs stand in the plant's corner.
        for (variant, x) in [plan.stairs.map { $0.maxX + 8 } ?? r.minX + 10, r.maxX - 40].enumerated() {
            StudioFurnitureArt.plant(ctx, CGRect(x: x, y: r.maxY - 48, width: 30, height: 30), variant: variant)
        }
        guard plan.hasServerRoom else { return }
        Art.vgradient(ctx, entry, Art.color("#b2a590"), Art.color("#8a7d68"))
        for sign: CGFloat in [-1, 1] {
            let hinge = CGPoint(x: entry.midX + sign * (entry.width / 2 - 2), y: entry.minY)
            let tip = CGPoint(x: hinge.x - sign * 14, y: hinge.y - 38)
            let jambY = hinge.y - 18
            polygon(ctx, [(hinge.x, hinge.y), (tip.x, tip.y), (tip.x, tip.y - 18), (hinge.x, jambY)],
                    Art.color("#a6c3bf", 0.75))
            for i in 0...5 {
                let t = CGFloat(i) / 5
                let x = hinge.x + (tip.x - hinge.x) * t, y = hinge.y + (tip.y - hinge.y) * t
                Art.line(ctx, CGPoint(x: x, y: y), CGPoint(x: x, y: y - 18), Art.color("#f6efe0", 0.65), width: 1)
            }
            Art.line(ctx, CGPoint(x: hinge.x, y: jambY), CGPoint(x: tip.x, y: tip.y - 18), Art.color("#745238"), width: 2)
            Art.line(ctx, hinge, tip, Art.color("#573a26"), width: 6)
            Art.line(ctx, hinge, tip, Art.color("#b98b56"), width: 3.5)
            Art.circle(ctx, tip, 1.8, Art.color("#d6b279"))
        }
        let mat = CGRect(x: entry.midX - 31, y: entry.minY - 17, width: 62, height: 15)
        Art.fill(ctx, mat, Art.color("#453d33"), radius: 1)
        Art.stroke(ctx, mat, Art.color("#9d896c"), width: 1, radius: 1)
        let welcome = Art.attributed("WELCOME", Art.font(7), Art.nsColor("#efe4ce"), kern: 1.4)
        Art.text(welcome, at: CGPoint(x: mat.midX - welcome.size().width / 2, y: mat.midY - welcome.size().height / 2))
    }

    /// Where the server room's glass front is drawn, in floor points: its sprite covers only this.
    static func glassRect(plan: FloorPlan) -> CGRect {
        let r = plan.server
        return CGRect(x: r.minX, y: r.maxY - 46 - 34, width: r.width, height: 46 + 34 + 2).insetBy(dx: -3, dy: -3)
    }

    /// The glass front alone, the size of `glassRect` (not the whole floor).
    static func glassOverlayTexture(plan: FloorPlan) -> SKTexture {
        let bounds = glassRect(plan: plan)
        return Art.texture(bounds.size) { ctx in
            ctx.translateBy(x: -bounds.minX, y: -bounds.minY)
            let r = plan.server, y = r.maxY - 46
            for left in [true, false] {
                let x = left ? r.minX + 12 : r.maxX - 12
                let end = left ? plan.serverDoor.minX : plan.serverDoor.maxX
                let wing = left ? x - 9 : x + 9
                polygon(ctx, [(x,y), (wing,y - 32), (wing,r.maxY - 32), (x,r.maxY)], Art.color("#9dc9d9", 0.2))
                Art.line(ctx, CGPoint(x: wing, y: y - 32), CGPoint(x: x, y: y), Art.color("#647280"), width: 2)
                let span = abs(end - x)
                let count = max(1, Int((span / 54).rounded()))
                let w = span / CGFloat(count)
                for i in 0..<count {
                    let pane = CGRect(x: min(x,end) + CGFloat(i) * w, y: y, width: w, height: 46)
                    Art.vgradient(ctx, pane, Art.color("#a7d5e8", 0.16), Art.color("#79bbd1", 0.24))
                    Art.stroke(ctx, pane.insetBy(dx: 0.6, dy: 0.6), Art.color("#39424b"), width: 1.2)
                    Art.line(ctx, CGPoint(x: pane.minX + 5, y: pane.maxY - 9),
                             CGPoint(x: pane.midX + 4, y: pane.minY + 6), Art.color("#ecfaff", 0.35), width: 1.5)
                }
                let railEnd = end + (left ? -1 : 1) // Allow for the rounded end cap at the opening.
                Art.line(ctx, CGPoint(x: x, y: y), CGPoint(x: railEnd, y: y), Art.color("#647280"), width: 2)
            }
        }
    }

    private static func serverRoom(_ ctx: CGContext, _ plan: FloorPlan) {
        let r = plan.server
        slabs(ctx, r, width: 33, height: 33, server: true)
        northWall(ctx, r, height: wallFaceHeight, server: true)
        header(ctx, r, "SERVER ROOM", maxWidth: r.width - 28)
        for left in [true, false] { sideWall(ctx, r, height: wallFaceHeight, left: left, width: 12, server: true) }
        cap(ctx, r.insetBy(dx: -3.5, dy: -3.5))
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
        Art.vgradient(ctx, plan.serverDoor.insetBy(dx: 0, dy: -1), Art.color("#857563"), Art.color("#565048"))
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
        Art.fill(ctx, r.offsetBy(dx: 4, dy: 5), Art.color("#0a0e13", 0.7), radius: 3)
        polygon(ctx, [(r.minX,r.minY), (r.minX + 6,r.minY - 22), (r.maxX + 6,r.minY - 22), (r.maxX,r.minY)], Art.color("#505a64"))
        polygon(ctx, [(r.maxX,r.minY), (r.maxX + 6,r.minY - 22), (r.maxX + 6,r.maxY - 12), (r.maxX,r.maxY)], Art.color("#181e25"))
        Art.line(ctx, CGPoint(x: r.minX + 6, y: r.minY - 21), CGPoint(x: r.maxX + 5, y: r.minY - 21),
                 Art.color("#849099"), width: 1)
        for i in 0..<4 {
            let offset = CGFloat(i) * 2.5
            Art.line(ctx, CGPoint(x: r.minX + 9 + offset * 0.28, y: r.minY - 6 - offset),
                     CGPoint(x: r.maxX - 5 + offset * 0.28, y: r.minY - 6 - offset),
                     Art.color("#303a44"), width: 1, dash: [3, 1.5])
        }
        Art.fill(ctx, r, Art.color("#414950"), radius: 2)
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

    // The two separated lights project the central casement mullion into the floor wash.
    private static func beam(_ ctx: CGContext, from origin: CGPoint, span: CGVector,
                             reach: CGVector, day: Bool, amber: Bool) {
        ctx.saveGState()
        ctx.concatenate(CGAffineTransform(a: span.dx, b: span.dy, c: reach.dx, d: reach.dy,
                                          tx: origin.x, ty: origin.y))
        let tint = day ? (amber ? "#ffd27d" : "#ffe599") : "#8ab4f8"
        for x: CGFloat in [0, 0.52] {
            let pane = CGRect(x: x, y: 0, width: 0.48, height: 1)
            Art.vgradient(ctx, pane, Art.color(tint, day ? 0.32 : 0.10), Art.color(tint, 0))
            if day {
                Art.vgradient(ctx, pane.divided(atDistance: 0.24, from: .minYEdge).slice,
                              Art.color("#fff4cc", 0.24), Art.color("#fff4cc", 0))
            }
        }
        ctx.restoreGState()
    }

    /// One piece of the hour's light: a small texture and where it sits (floor points).
    struct LightPatch {
        var texture: SKTexture
        var rect: CGRect
    }

    /// The hour's light as small patches, one per window beam (and, at night, a lamp pool per
    /// desk), not a bitmap the size of the floor. Soft gradients: one pixel per point.
    static func daylight(plan: FloorPlan, hour: Int) -> [LightPatch] {
        let day = (6..<19).contains(hour), amber = hour < 8 || hour >= 16
        var patches: [LightPatch] = []
        func patch(clip: CGRect, from origin: CGPoint, span: CGVector, reach: CGVector) {
            let corners = [origin, CGPoint(x: origin.x + span.dx, y: origin.y + span.dy),
                           CGPoint(x: origin.x + reach.dx, y: origin.y + reach.dy),
                           CGPoint(x: origin.x + span.dx + reach.dx, y: origin.y + span.dy + reach.dy)]
            let xs = corners.map(\.x), ys = corners.map(\.y)
            let box = CGRect(x: xs.min()!, y: ys.min()!, width: xs.max()! - xs.min()!, height: ys.max()! - ys.min()!)
                .intersection(clip).integral
            guard !box.isNull, box.width >= 2, box.height >= 2 else { return }
            let texture = Art.texture(box.size, scale: 1) { ctx in
                ctx.translateBy(x: -box.minX, y: -box.minY)
                ctx.clip(to: clip)
                beam(ctx, from: origin, span: span, reach: reach, day: day, amber: amber)
            }
            patches.append(LightPatch(texture: texture, rect: box))
        }
        for office in plan.offices {
            let r = office.rect
            let h = wallHeight(for: office, plan: plan)
            var floor = r.divided(atDistance: h, from: .minYEdge).remainder
            let left = office.side == .left
            floor = floor.divided(atDistance: 20, from: left ? .minXEdge : .maxXEdge).remainder
            let depth: CGFloat = day ? 155 : 82
            for bay in northWindows(office, height: h) {
                patch(clip: floor, from: CGPoint(x: bay.minX, y: floor.minY), span: CGVector(dx: bay.width, dy: 0),
                      reach: CGVector(dx: 52, dy: depth))
            }
            for slot in office.windows {
                if slot.height > slot.width {
                    let top = max(slot.minY, floor.minY + 8)
                    for bay in sideBays(slot, top: top) {
                        patch(clip: floor, from: CGPoint(x: left ? floor.minX : floor.maxX, y: bay.minY),
                              span: CGVector(dx: 0, dy: bay.height), reach: CGVector(dx: left ? depth : -depth, dy: 50))
                    }
                } else if slot.minY >= r.maxY {
                    patch(clip: floor, from: CGPoint(x: slot.minX, y: floor.maxY), span: CGVector(dx: slot.width, dy: 0),
                          reach: CGVector(dx: 52, dy: -depth))
                }
            }
        }
        if plan.hasServerRoom {
            patch(clip: plan.lobby.insetBy(dx: 12, dy: 2), from: CGPoint(x: plan.entrance.minX, y: plan.lobby.maxY),
                  span: CGVector(dx: plan.entrance.width, dy: 0), reach: CGVector(dx: 40, dy: -96))
        }
        if !day {
            let pool = Art.texture(CGSize(width: 68, height: 46), scale: 1) { ctx in
                wash(ctx, center: CGPoint(x: 34, y: 23), width: 34, height: 23, color: Art.color("#ffd18d", 0.18))
            }
            for ws in plan.workstations {
                patches.append(LightPatch(texture: pool, rect: CGRect(x: ws.rect.minX + 18 - 34, y: ws.rect.minY + 24 - 23, width: 68, height: 46)))
            }
        }
        return patches
    }
}
