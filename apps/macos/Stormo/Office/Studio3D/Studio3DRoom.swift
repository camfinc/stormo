import AppKit
import RealityKit
import StormoKit

/// The spike's room: one office (the first with two or more people, else the first) built from the
/// FloorPlan, with its people. Floor points map to world metres at `k`.
extension Studio3DRenderView {
    static let k: Float = 0.01
    /// A desk chair stands this far behind its seat point (points): the person sits on its cushion,
    /// clear of its back.
    static let chairBehindSeat: CGFloat = 22
    /// A seated person sits this far back from their seat point (points), clear of the desk's edge;
    /// their chair stands back with them.
    static let seatBack: CGFloat = 6

    /// Furniture models and their footprint's longer side in metres (one table, not literals).
    static let catalog: [String: Float] = [
        "desk": 1.48, "chairDesk": 0.5, "computerScreen": 0.62, "computerKeyboard": 0.42,
        "lampRoundTable": 0.2, "trashcan": 0.26, "pottedPlant": 0.42, "plantSmall1": 0.26,
        "bookcaseOpen": 0.9, "loungeSofa": 1.4, "tableCoffee": 0.7, "sideTable": 0.4,
    ]

    /// A floor point (y down) in the world (x right, z toward the viewer).
    func world(_ p: CGPoint, y: Float = 0) -> SIMD3<Float> {
        [Float(p.x) * Self.k, y, Float(p.y) * Self.k]
    }

    // MARK: Materials

    /// A tiling texture drawn in Core Graphics (y down), `size` pixels square.
    func texture(_ size: Int = 512, _ draw: (CGContext) -> Void) -> TextureResource? {
        guard let ctx = CGContext(data: nil, width: size, height: size, bitsPerComponent: 8, bytesPerRow: 0,
                                  space: CGColorSpace(name: CGColorSpace.sRGB)!, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { return nil }
        ctx.translateBy(x: 0, y: CGFloat(size))
        ctx.scaleBy(x: 1, y: -1)
        draw(ctx)
        guard let image = ctx.makeImage() else { return nil }
        return try? TextureResource(image: image, options: .init(semantic: .color))
    }

    static func hash(_ i: Int) -> CGFloat { CGFloat((i &* 2654435761) & 0xffff) / 65535 }

    /// Oak planks (one tile is 2 × 2 m), parquet staves, carpet weave or polished concrete.
    func floorMaterial(_ kind: String, tiles: SIMD2<Float>) -> RealityKit.Material {
        let tex = texture { ctx in
            switch kind {
            case "library":
                let tones = ["#955c34", "#7d4a28", "#a5673c"]
                for row in 0..<32 {
                    for col in 0..<16 {
                        let i = row * 16 + col
                        ctx.setFillColor(Art.color(tones[i % 3]))
                        let r = row.isMultiple(of: 2) ? CGRect(x: col * 32, y: row * 16, width: 32, height: 16) : CGRect(x: col * 32 + 16, y: row * 16, width: 32, height: 16)
                        ctx.fill(r.insetBy(dx: 0.6, dy: 0.6))
                    }
                }
            case "slate", "server":
                // Stone slabs in a running bond (halls), darker and finer for the server room.
                let dark = kind == "server"
                ctx.setFillColor(Art.color(dark ? "#1d2127" : "#2f2c29"))
                ctx.fill(CGRect(x: 0, y: 0, width: 512, height: 512))
                let tones = dark ? ["#2a3038", "#262b33", "#2e353e"] : ["#3d3935", "#45403b", "#383430"]
                let size = dark ? 64 : 128
                for row in 0..<(512 / size) {
                    for col in -1..<(512 / size) {
                        let x = col * size + (row.isMultiple(of: 2) ? 0 : size / 2)
                        ctx.setFillColor(Art.color(tones[(row * 3 + col + 3) % 3]))
                        ctx.fill(CGRect(x: x, y: row * size, width: size, height: size).insetBy(dx: 1.5, dy: 1.5))
                    }
                }
            case "terrazzo":
                ctx.setFillColor(Art.color("#d9ccb2"))
                ctx.fill(CGRect(x: 0, y: 0, width: 512, height: 512))
                let chips = ["#a7865c", "#80634a", "#5b554f", "#fff6e1"]
                for i in 0..<5000 {
                    ctx.setFillColor(Art.color(chips[i % 4], 0.55))
                    let s = 1.5 + Self.hash(i * 13) * 3
                    ctx.fillEllipse(in: CGRect(x: Self.hash(i * 3) * 512, y: Self.hash(i * 7) * 512, width: s, height: s * 0.8))
                }
            case "carpet":
                ctx.setFillColor(Art.color("#4a4c50"))
                ctx.fill(CGRect(x: 0, y: 0, width: 512, height: 512))
                for i in 0..<9000 {
                    ctx.setFillColor(Art.color(Self.hash(i) > 0.5 ? "#5a5c61" : "#3c3e42", 0.8))
                    ctx.fill(CGRect(x: Self.hash(i * 3) * 512, y: Self.hash(i * 7) * 512, width: 1.5, height: 1.5))
                }
            case "concrete":
                ctx.setFillColor(Art.color("#bcae98"))
                ctx.fill(CGRect(x: 0, y: 0, width: 512, height: 512))
                for i in 0..<400 {
                    ctx.setFillColor(Art.color(Self.hash(i) > 0.5 ? "#c8bba6" : "#ad9f8a", 0.35))
                    let s = 10 + Self.hash(i * 5) * 40
                    ctx.fillEllipse(in: CGRect(x: Self.hash(i * 3) * 512, y: Self.hash(i * 11) * 512, width: s, height: s * 0.6))
                }
            default:
                // Oak boards 16 cm wide, staggered, four tones and a little grain.
                let tones = ["#ca985f", "#bc8a51", "#d6a66f", "#b28048"]
                for row in 0..<16 {
                    var x = -CGFloat((row * 97) % 160)
                    var col = 0
                    while x < 512 {
                        let len = 120 + Self.hash(row * 31 + col) * 120
                        ctx.setFillColor(Art.color(tones[(row * 7 + col) % 4]))
                        ctx.fill(CGRect(x: x, y: CGFloat(row * 32), width: len, height: 32).insetBy(dx: 0.8, dy: 0.8))
                        ctx.setStrokeColor(Art.color("#7a5230", 0.18))
                        ctx.setLineWidth(0.8)
                        for g in 0..<3 {
                            let y = CGFloat(row * 32) + 6 + CGFloat(g) * 9
                            ctx.move(to: CGPoint(x: x + 6, y: y))
                            ctx.addLine(to: CGPoint(x: x + len - 8, y: y + 1.5))
                        }
                        ctx.strokePath()
                        x += len
                        col += 1
                    }
                }
            }
        }
        var m = PhysicallyBasedMaterial()
        if let tex { m.baseColor = .init(texture: .init(tex)) }
        m.roughness = .init(floatLiteral: kind == "concrete" ? 0.55 : 0.75)
        m.textureCoordinateTransform.scale = tiles
        return m
    }

    func flat(_ hex: String, roughness: Float = 0.85) -> RealityKit.Material {
        var m = PhysicallyBasedMaterial()
        m.baseColor = .init(tint: Art.nsColor(hex))
        m.roughness = .init(floatLiteral: roughness)
        return m
    }

    /// Studio's own wall art (map, board, moodboard, shelves) drawn by its Core Graphics code onto a
    /// plane on the back wall: the 3D room keeps the 2D style's illustrations.
    func wallArt(_ kind: String, hue: String, size: CGSize) -> ModelEntity? {
        let sk = Art.texture(size) { ctx in StudioFurnitureArt.wallArt(ctx, kind, wallRect: CGRect(origin: .zero, size: size), hue: hue) }
        guard let cg = sk.cgImage() as CGImage?, let tex = try? TextureResource(image: cg, options: .init(semantic: .color)) else { return nil }
        var m = PhysicallyBasedMaterial()
        m.baseColor = .init(texture: .init(tex))
        m.roughness = .init(floatLiteral: 0.8)
        m.blending = .transparent(opacity: .init(floatLiteral: 1))
        let plane = ModelEntity(mesh: .generatePlane(width: Float(size.width) * Self.k, height: Float(size.height) * Self.k), materials: [m])
        return plane
    }

    /// Every material of a model set to one flat colour (Kenney's pastel chairs to office charcoal).
    func tint(_ e: Entity, _ hex: String) {
        if var model = e.components[ModelComponent.self] {
            model.materials = model.materials.map { _ in flat(hex, roughness: 0.6) }
            e.components.set(model)
        }
        for c in e.children { tint(c, hex) }
    }

    func box(_ size: SIMD3<Float>, _ material: RealityKit.Material, at p: SIMD3<Float>) -> ModelEntity {
        let m = ModelEntity(mesh: .generateBox(size: size), materials: [material])
        m.position = p
        return m
    }

    // MARK: Furniture and people

    /// A catalog model, loaded once and cloned, scaled to its catalog width, its footprint centred
    /// on `p` and its base on `p.y` (the kit's models have their origin at a corner, not their middle).
    func place(_ name: String, cache: inout [String: Entity], in parent: Entity, at p: SIMD3<Float>, turn: Float = 0, width: Float? = nil) async -> Entity? {
        if Studio3DSpike.env["STORMO_3D_NOFURNITURE"] != nil { return nil }
        if cache[name] == nil { cache[name] = await load("furniture/\(name).usdz") }
        guard let proto = cache[name] else { return nil }
        let e = proto.clone(recursive: true)
        let b = proto.visualBounds(relativeTo: nil)
        let footprint = max(b.extents.x, b.extents.z)
        let want = width ?? Self.catalog[name] ?? footprint
        let scale = footprint > 0 ? want / footprint : 1
        let turned = simd_quatf(angle: turn, axis: [0, 1, 0])
        e.scale = .init(repeating: scale)
        e.orientation = turned
        e.position = p - turned.act([b.center.x, 0, b.center.z] * scale) - [0, b.min.y * scale, 0]
        parent.addChild(e)
        return e
    }

    /// A monitor's pictures as the 2D floor draws them (ScreenArt): its app lit while its person
    /// works, dimmed on an alert, a screensaver's dot in their unit's colour while they are at the
    /// desk, dark while they are away.
    static func screenImages(app: String, hue: String) -> [Studio3DMetal.ScreenLook: CGImage] {
        // The glass is about 1.62:1; the app's window keeps the 2D floor's proportions, centred on it.
        let size = CGSize(width: 208, height: 128)
        guard let art = ScreenArt.content(app: app, size: CGSize(width: 208, height: 112)).cgImage() as CGImage? else { return [:] }
        func draw(_ paint: (CGContext, CGRect) -> Void) -> CGImage? {
            let w = Int(size.width), h = Int(size.height)
            guard let ctx = CGContext(data: nil, width: w, height: h, bitsPerComponent: 8, bytesPerRow: 0,
                                      space: CGColorSpace(name: CGColorSpace.sRGB)!, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { return nil }
            let r = CGRect(x: 0, y: 0, width: w, height: h)
            ctx.setFillColor(Art.color("#070b0f"))
            ctx.fill(r)
            paint(ctx, r)
            return ctx.makeImage()
        }
        func window(on ctx: CGContext, _ r: CGRect) {
            ctx.draw(art, in: CGRect(x: 0, y: (r.height - 112) / 2, width: r.width, height: 112))
        }
        var out: [Studio3DMetal.ScreenLook: CGImage] = [:]
        out[.work] = draw(window)
        out[.alert] = draw { ctx, r in
            window(on: ctx, r)
            ctx.setFillColor(Art.color("#070b0f", 0.45))
            ctx.fill(r)
        }
        out[.idle] = draw { ctx, r in
            let dot = CGRect(x: r.midX - 9, y: r.midY - 9, width: 18, height: 18)
            ctx.setShadow(offset: .zero, blur: 14, color: Art.color(hue))
            ctx.setFillColor(Art.mix(hue, "#ffffff", 0.2))
            ctx.addPath(CGPath(roundedRect: dot, cornerWidth: 4, cornerHeight: 4, transform: nil))
            ctx.fillPath()
        }
        out[.off] = draw { ctx, r in
            ctx.setFillColor(Art.color("#0d1117"))
            ctx.fill(r.insetBy(dx: 2, dy: 2))
        }
        return out
    }

    /// What an entity covers on the floor plan (points, y down), as it stands.
    func planBounds(_ e: Entity) -> CGRect {
        let b = e.visualBounds(relativeTo: nil)
        return CGRect(x: CGFloat(b.min.x / Self.k), y: CGFloat(b.min.z / Self.k),
                      width: CGFloat(b.extents.x / Self.k), height: CGFloat(b.extents.z / Self.k))
    }

    /// Slides an entity the least way that keeps it within `r` (a room inside its walls). False,
    /// and left where it was, when it is too big for it.
    @discardableResult
    func keep(_ e: Entity, inside r: CGRect) -> Bool {
        let b = planBounds(e)
        guard b.width <= r.width, b.height <= r.height else { return false }
        let dx = b.minX < r.minX ? r.minX - b.minX : b.maxX > r.maxX ? r.maxX - b.maxX : 0
        let dz = b.minY < r.minY ? r.minY - b.minY : b.maxY > r.maxY ? r.maxY - b.maxY : 0
        e.position += [Float(dx) * Self.k, 0, Float(dz) * Self.k]
        return true
    }

    /// The palette with this person's colours painted into the cells their model uses.
    func palette(for sprite: ResolvedSprite, cells: [String: [(Int, Int)]]) -> TextureResource? {
        guard let dir = Studio3DSpike.assets, let base = NSImage(contentsOf: dir.appending(path: "people/colormap.png")),
              let cg = base.cgImage(forProposedRect: nil, context: nil, hints: nil) else { return nil }
        let w = cg.width, h = cg.height
        guard let ctx = CGContext(data: nil, width: w, height: h, bitsPerComponent: 8, bytesPerRow: 0,
                                  space: CGColorSpace(name: CGColorSpace.sRGB)!, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { return nil }
        ctx.draw(cg, in: CGRect(x: 0, y: 0, width: w, height: h))
        let cw = CGFloat(w) / 16, ch = CGFloat(h) / 4
        for (part, hex) in [("skin", sprite.skin), ("hair", sprite.hair), ("shirt", sprite.shirt), ("pants", sprite.pants)] {
            for (row, col) in cells[part] ?? [] {
                let r = CGRect(x: CGFloat(col) * cw, y: CGFloat(h) - CGFloat(row + 1) * ch, width: cw, height: ch)
                let g = CGGradient(colorsSpace: CGColorSpace(name: CGColorSpace.sRGB), colors: [Art.color(hex), Art.mix(hex, "#1c1410", 0.22)] as CFArray, locations: [0, 1])!
                ctx.saveGState()
                ctx.clip(to: r)
                ctx.drawLinearGradient(g, start: CGPoint(x: r.midX, y: r.maxY), end: CGPoint(x: r.midX, y: r.minY), options: [])
                ctx.restoreGState()
            }
        }
        guard let out = ctx.makeImage() else { return nil }
        return try? TextureResource(image: out, options: .init(semantic: .color))
    }

    func retexture(_ e: Entity, _ texture: TextureResource) {
        if var model = e.components[ModelComponent.self] {
            model.materials = model.materials.map { m in
                guard var pbr = m as? PhysicallyBasedMaterial else { return m }
                pbr.baseColor.texture = .init(texture)
                return pbr
            }
            e.components.set(model)
        }
        for c in e.children { retexture(c, texture) }
    }

    /// Palette cells per model (found with tools/cells.py: the faces' cell and height).
    static let cells: [String: [String: [(Int, Int)]]] = [
        "male-a": ["hair": [(3, 7)], "skin": [(2, 3)], "shirt": [(2, 9)], "pants": [(1, 1)]],
        "female-a": ["hair": [(3, 7)], "skin": [(2, 3), (2, 5)], "shirt": [(1, 5)], "pants": [(1, 1)]],
    ]

    /// The model for a hair style.
    static func model(for sprite: ResolvedSprite) -> String {
        ["long", "updo", "curly"].contains(sprite.hairStyle) ? "female-a" : "male-a"
    }

    /// A person: the model for their hair style, in their colours, playing `clip`.
    func person(_ id: String, sprite: ResolvedSprite, clip: String, height: Float) async -> Entity? {
        let model = Self.model(for: sprite)
        guard let e = await load("people/\(model)-\(clip).usdz") else { return nil }
        let b = e.visualBounds(relativeTo: nil)
        e.scale = .init(repeating: b.extents.y > 0 ? height / b.extents.y : 1)
        if let t = palette(for: sprite, cells: Self.cells[model] ?? [:]) { retexture(e, t) }
        if let anim = e.availableAnimations.first { e.playAnimation(anim.repeat()) }
        e.name = "agent:\(id)"
        e.generateCollisionShapes(recursive: true)
        return e
    }

    // MARK: The room

    func room(fleet: Fleet, look: OfficeLook) async {
        let started = Date()
        let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, fitting: 1.8,
                             shapes: OfficeStyle.studio.shapes, wallReserve: OfficeStyle.studio.wallReserve, racksAtBackWall: true)
        let byUnit = Dictionary(grouping: fleet.agents, by: \.unit)
        guard let office = plan.offices.first(where: { (byUnit[$0.unit.id]?.count ?? 0) >= 2 }) ?? plan.offices.first else { return }
        let r = office.rect
        var cache: [String: Entity] = [:]
        // Built detached; attached at the end only if no newer build started meanwhile.
        let stage = Entity()
        let generation = beginBuild()
        var plates: [(String, Entity, Float)] = []

        // Floor, the back wall with open windows (the sun comes through them), low wall caps.
        let wallH: Float = 1.6, cap: Float = 0.16, t: Float = 0.1
        let w = Float(r.width) * Self.k, d = Float(r.height) * Self.k
        let c = world(CGPoint(x: r.midX, y: r.midY))
        let floor = ModelEntity(mesh: .generatePlane(width: w, depth: d), materials: [floorMaterial(look.floor(unit: office.unit.id), tiles: [w / 2, d / 2])])
        floor.position = c
        stage.addChild(floor)
        let plaster = flat("#f1e7d4"), walnut = flat("#4a3424", roughness: 0.6), trim = flat("#8f6a47", roughness: 0.6)
        let back = c.z - d / 2 - t / 2
        let sill: Float = 0.75, head: Float = 1.35
        let panes = 3, paneW = w * 0.13, gap = w * 0.05
        let start = c.x - w * 0.36
        var x = c.x - w / 2 - t
        for i in 0..<panes {
            let px = start + Float(i) * (paneW + gap)
            stage.addChild(box([px - x, wallH, t], plaster, at: [(x + px) / 2, wallH / 2, back]))
            stage.addChild(box([paneW, sill, t], plaster, at: [px + paneW / 2, sill / 2, back]))
            stage.addChild(box([paneW, wallH - head, t], plaster, at: [px + paneW / 2, (head + wallH) / 2, back]))
            stage.addChild(box([paneW + 0.06, 0.04, t + 0.04], trim, at: [px + paneW / 2, sill, back]))
            x = px + paneW
        }
        stage.addChild(box([c.x + w / 2 + t - x, wallH, t], plaster, at: [(x + c.x + w / 2 + t) / 2, wallH / 2, back]))
        stage.addChild(box([w + 2 * t, 0.04, t + 0.02], walnut, at: [c.x, wallH, back]))
        stage.addChild(box([w + 2 * t, 0.08, 0.02], trim, at: [c.x, 0.04, back + t / 2 + 0.01]))
        for (sx, outer) in [(c.x - w / 2 - t / 2, office.side == .left), (c.x + w / 2 + t / 2, office.side == .right)] {
            let h = outer ? wallH : cap
            stage.addChild(box([t, h, d], outer ? plaster : walnut, at: [sx, h / 2, c.z]))
        }
        stage.addChild(box([w + 2 * t, cap, t], walnut, at: [c.x, cap / 2, c.z + d / 2 + t / 2]))
        // Outside the windows: a bright ground beyond the wall, seen through them from above. Lying
        // flat, it never stands between the sun and the windows.
        // Only 1.1 m deep: the camera sees ground that close behind the wall through the windows,
        // never over the wall's top (that needs wallH / tan(pitch), about 1.3 m).
        let outside = ModelEntity(mesh: .generatePlane(width: w, depth: 1.1), materials: [UnlitMaterial(color: .white)])
        outside.position = [c.x, -0.02, back - t / 2 - 0.55]
        outside.components.set(DynamicLightShadowComponent(castsShadow: false))
        if Studio3DSpike.env["STORMO_3D_NOOUTSIDE"] == nil { stage.addChild(outside) }
        let artSize = CGSize(width: 112, height: 56)
        if let art = wallArt(office.wall, hue: office.hue, size: artSize) {
            art.position = [c.x + w * 0.27, 1.05, back + t / 2 + 0.004]
            stage.addChild(art)
        }

        // Desks from the plan's workstations.
        let deskTop: Float = 0.74
        for ws in plan.workstations where ws.office == office.unit.id {
            let desk = CGRect(x: ws.rect.minX + 4, y: ws.rect.minY + 8, width: 148, height: 62)
            _ = await place("desk", cache: &cache, in: stage, at: world(CGPoint(x: desk.midX, y: desk.midY)))
            let apps = ws.agent.flatMap { id in fleet.agents.first { $0.id == id } }.map { look.desk(for: $0).apps.count } ?? 1
            for (i, m) in OfficeGeometry.monitors(ws, count: apps).enumerated() {
                _ = await place("computerScreen", cache: &cache, in: stage, at: world(CGPoint(x: m.rect.midX, y: desk.minY + 14), y: deskTop),
                                turn: Float(i == 0 ? 1 : -1) * (apps > 1 ? 0.12 : 0), width: Float(m.rect.width) * Self.k * 1.1)
            }
            _ = await place("computerKeyboard", cache: &cache, in: stage, at: world(CGPoint(x: desk.midX, y: desk.midY + 6), y: deskTop))
            _ = await place("lampRoundTable", cache: &cache, in: stage, at: world(CGPoint(x: desk.minX + 14, y: desk.minY + 14), y: deskTop))
            if let chair = await place("chairDesk", cache: &cache, in: stage, at: world(CGPoint(x: ws.seat.x, y: ws.seat.y + Self.seatBack + Self.chairBehindSeat)), turn: .pi) { tint(chair, "#3a3d40") }
            _ = await place("trashcan", cache: &cache, in: stage, at: world(CGPoint(x: desk.maxX - 6, y: desk.maxY + 24)))
        }
        _ = await place("pottedPlant", cache: &cache, in: stage, at: world(CGPoint(x: r.maxX - 40, y: r.minY + 34)))
        _ = await place("plantSmall1", cache: &cache, in: stage, at: world(CGPoint(x: r.minX + 30, y: r.maxY - 30)))

        // People, seated; one walk behind the desks (occlusion); one on a real FloorPlan route.
        let height: Float = Float(Studio3DSpike.env["STORMO_3D_HEIGHT"] ?? "") ?? 0.8
        let people = Studio3DSpike.env["STORMO_3D_NOPEOPLE"] != nil ? [] : (byUnit[office.unit.id] ?? [])
        for a in people {
            guard let ws = plan.workstation(of: a.id), let e = await person(a.id, sprite: look.sprite(for: a), clip: "sit", height: height) else { continue }
            e.position = world(CGPoint(x: ws.seat.x, y: ws.seat.y + Self.seatBack), y: Studio3DLive.chairSeat)
            e.orientation = simd_quatf(angle: .pi, axis: [0, 1, 0])
            stage.addChild(e)
            plates.append((a.name, e, height + 0.15))
        }
        var walkers: [(Entity, [SIMD3<Float>])] = []
        let deskTops = plan.workstations.filter { $0.office == office.unit.id }.map(\.rect.minY)
        if let first = people.first, let walker = await person("\(first.id)-walk", sprite: look.sprite(for: first), clip: "walk", height: height) {
            let y = (deskTops.min() ?? r.midY) - 4
            stage.addChild(walker)
            plates.append(("\(first.name) (behind the desk)", walker, height + 0.15))
            walkers.append((walker, [world(CGPoint(x: r.minX + 40, y: y)), world(CGPoint(x: r.maxX - 40, y: y))]))
        }
        if let second = people.dropFirst().first ?? people.first, let spot = plan.spot("window", for: second.id),
           let route = plan.path(for: second.id, to: spot),
           let walker = await person("\(second.id)-route", sprite: look.sprite(for: second), clip: "walk", height: height) {
            stage.addChild(walker)
            walkers.append((walker, route.map { world($0) }))
        }
        let crowd = Int(Studio3DSpike.env["STORMO_3D_CROWD"] ?? "") ?? 0
        for i in 0..<crowd where !fleet.agents.isEmpty {
            let a = fleet.agents[i % fleet.agents.count]
            guard let e = await person("crowd-\(i)", sprite: look.sprite(for: a), clip: i.isMultiple(of: 2) ? "walk" : "idle", height: height) else { continue }
            e.position = world(CGPoint(x: r.minX + 40 + CGFloat(i) * (r.width - 80) / CGFloat(max(1, crowd)), y: r.maxY - 30))
            stage.addChild(e)
        }
        // Walkers move on the render clock: steady pace, facing the way they go, looping.
        var clocks = walkers.map { _ in Float(0) }
        let walkerFrame: (TimeInterval) -> Void = { dt in
            for (i, (e, pts)) in walkers.enumerated() where pts.count > 1 {
                clocks[i] += Float(dt) * 0.9
                let segs = zip(pts, pts.dropFirst()).map { simd_length($1 - $0) }
                let total = segs.reduce(0, +)
                guard total > 0 else { continue }
                var s = clocks[i].truncatingRemainder(dividingBy: total)
                for (j, len) in segs.enumerated() {
                    if s <= len || j == segs.count - 1 {
                        let a = pts[j], b = pts[j + 1], dir = b - a
                        e.position = a + dir * (len > 0 ? min(1, s / len) : 0)
                        e.orientation = simd_quatf(angle: atan2(dir.x, dir.z), axis: [0, 1, 0])
                        break
                    }
                    s -= len
                }
            }
        }

        // The sun by the hour: high from the north-west through the windows by day, a low blue
        // moon at night with desk lamps.
        let hour = Int(Studio3DSpike.env["STORMO_OFFICE_HOUR"] ?? "") ?? Calendar.current.component(.hour, from: Date())
        let day = (7..<19).contains(hour)
        let sun = DirectionalLight()
        sun.light.color = day ? NSColor(calibratedRed: 1, green: 0.9, blue: 0.75, alpha: 1) : NSColor(calibratedRed: 0.55, green: 0.62, blue: 0.9, alpha: 1)
        sun.light.intensity = day ? 3600 : 700
        if Studio3DSpike.env["STORMO_3D_NOSHADOW"] == nil {
            sun.shadow = DirectionalLightComponent.Shadow(maximumDistance: 45, depthBias: 1)
        }
        sun.look(at: c, from: c + (day ? [-2.5, 8.5, -3.2] : [2, 6, 3]), relativeTo: nil)
        stage.addChild(sun)
        sky(day: day)
        if var m = outside.components[ModelComponent.self] {
            m.materials = [UnlitMaterial(color: day ? NSColor(calibratedRed: 1, green: 0.95, blue: 0.82, alpha: 1) : NSColor(calibratedRed: 0.12, green: 0.15, blue: 0.28, alpha: 1))]
            outside.components.set(m)
        }
        if !day {
            for ws in plan.workstations where ws.office == office.unit.id {
                let lamp = PointLight()
                lamp.light.color = NSColor(calibratedRed: 1, green: 0.78, blue: 0.5, alpha: 1)
                lamp.light.intensity = 9000
                lamp.light.attenuationRadius = 2.2
                lamp.position = world(CGPoint(x: ws.rect.minX + 18, y: ws.rect.minY + 22), y: 1.1)
                stage.addChild(lamp)
            }
        }
        guard isCurrent(generation) else { return }
        root.addChild(stage)
        onFrame = walkerFrame
        for (text, e, lift) in plates { addPlate(text, on: e, lift: lift) }
        let aspect = Float(max(1, bounds.height) / max(1, bounds.width))
        aimTelephoto(at: c + [0, 0.3, 0], halfHeight: max(w * 0.56 * aspect, d * 0.62))
        print("3d-room: \(office.unit.id) \(people.count) people, built in \(String(format: "%.2f", Date().timeIntervalSince(started))) s, hour \(hour)")

        try? await Task.sleep(for: .seconds(2))
        for a in people {
            guard let e = root.findEntity(named: "agent:\(a.id)"),
                  let p = project(e.position(relativeTo: nil) + [0, height * 0.7, 0]) else { continue }
            print("3d-click-check: \(a.id) -> \(agent(at: p) ?? "nothing")")
        }
    }
}
