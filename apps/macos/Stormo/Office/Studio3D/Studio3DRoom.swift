#if DEBUG
import AppKit
import RealityKit
import StormoKit

/// Step 3 of the spike: one office (the first unit's room with two or more people, else the first
/// room) built from the FloorPlan, with its people. Floor points map to world metres at `k`.
extension Studio3DARView {
    private static let k: Float = 0.01

    /// A floor point (y down) in the world (x right, z toward the viewer).
    private func world(_ p: CGPoint, y: Float = 0) -> SIMD3<Float> {
        [Float(p.x) * Self.k, y, Float(p.y) * Self.k]
    }

    private func box(_ size: SIMD3<Float>, _ color: NSColor, at p: SIMD3<Float>, name: String = "") -> ModelEntity {
        let m = ModelEntity(mesh: .generateBox(size: size), materials: [SimpleMaterial(color: color, roughness: 0.85, isMetallic: false)])
        m.position = p
        m.name = name
        return m
    }

    /// A model loaded once and cloned, scaled so its footprint's longer side is `width` metres.
    private func place(_ name: String, cache: inout [String: Entity], width: Float, at p: SIMD3<Float>, turn: Float = 0) async -> Entity? {
        if Studio3DSpike.env["STORMO_3D_NOFURNITURE"] != nil { return nil }
        if cache[name] == nil { cache[name] = await load("furniture/\(name).usdz") }
        guard let proto = cache[name] else { return nil }
        let e = proto.clone(recursive: true)
        let b = proto.visualBounds(relativeTo: nil)
        let footprint = max(b.extents.x, b.extents.z)
        e.scale = .init(repeating: footprint > 0 ? width / footprint : 1)
        e.orientation = simd_quatf(angle: turn, axis: [0, 1, 0])
        e.position = p
        return e
    }

    /// The palette with this person's colours painted into the cells their model uses.
    private func palette(for sprite: ResolvedSprite, cells: [String: [(Int, Int)]]) -> TextureResource? {
        guard let dir = Studio3DSpike.assets, let base = NSImage(contentsOf: dir.appending(path: "people/colormap.png")),
              let cg = base.cgImage(forProposedRect: nil, context: nil, hints: nil) else { return nil }
        let w = cg.width, h = cg.height
        guard let ctx = CGContext(data: nil, width: w, height: h, bitsPerComponent: 8, bytesPerRow: 0,
                                  space: CGColorSpace(name: CGColorSpace.sRGB)!, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { return nil }
        ctx.draw(cg, in: CGRect(x: 0, y: 0, width: w, height: h))
        let cw = CGFloat(w) / 16, ch = CGFloat(h) / 4
        for (part, hex) in [("skin", sprite.skin), ("hair", sprite.hair), ("shirt", sprite.shirt), ("pants", sprite.pants)] {
            for (row, col) in cells[part] ?? [] {
                // CG's origin is bottom-left: row 0 is the top band.
                let r = CGRect(x: CGFloat(col) * cw, y: CGFloat(h) - CGFloat(row + 1) * ch, width: cw, height: ch)
                let top = Art.color(hex), bottom = Art.mix(hex, "#1c1410", 0.22)
                let g = CGGradient(colorsSpace: CGColorSpace(name: CGColorSpace.sRGB), colors: [top, bottom] as CFArray, locations: [0, 1])!
                ctx.saveGState()
                ctx.clip(to: r)
                ctx.drawLinearGradient(g, start: CGPoint(x: r.midX, y: r.maxY), end: CGPoint(x: r.midX, y: r.minY), options: [])
                ctx.restoreGState()
            }
        }
        guard let out = ctx.makeImage() else { return nil }
        return try? TextureResource(image: out, options: .init(semantic: .color))
    }

    private func retexture(_ e: Entity, _ texture: TextureResource) {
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
    private static let cells: [String: [String: [(Int, Int)]]] = [
        "male-a": ["hair": [(3, 7)], "skin": [(2, 3)], "shirt": [(2, 9)], "pants": [(1, 1)]],
        "female-a": ["hair": [(3, 7)], "skin": [(2, 3), (2, 5)], "shirt": [(1, 5)], "pants": [(1, 1)]],
    ]

    /// A person: the model for their hair style, in their colours, playing `clip`.
    private func person(_ id: String, sprite: ResolvedSprite, clip: String, height: Float) async -> Entity? {
        let model = ["long", "updo", "curly"].contains(sprite.hairStyle) ? "female-a" : "male-a"
        guard let e = await load("people/\(model)-\(clip).usdz") else { return nil }
        let b = e.visualBounds(relativeTo: nil)
        e.scale = .init(repeating: b.extents.y > 0 ? height / b.extents.y : 1)
        if let t = palette(for: sprite, cells: Self.cells[model] ?? [:]) { retexture(e, t) }
        if let anim = e.availableAnimations.first { e.playAnimation(anim.repeat()) }
        e.name = "agent:\(id)"
        e.generateCollisionShapes(recursive: true)
        return e
    }

    func room(fleet: Fleet, look: OfficeLook) async {
        let started = Date()
        let plan = FloorPlan(units: fleet.units, agents: fleet.agents, look: look, fitting: 1.8,
                             shapes: OfficeStyle.studio.shapes, wallReserve: OfficeStyle.studio.wallReserve, racksAtBackWall: true)
        let byUnit = Dictionary(grouping: fleet.agents, by: \.unit)
        guard let office = plan.offices.first(where: { (byUnit[$0.unit.id]?.count ?? 0) >= 2 }) ?? plan.offices.first else { return }
        let r = office.rect
        let root = AnchorEntity(world: .zero)
        scene.addAnchor(root)
        var cache: [String: Entity] = [:]

        // The room: an oak floor, the back wall as a cutaway face, the other walls as low caps.
        let wallH: Float = 1.6, cap: Float = 0.16, t: Float = 0.08
        let oak = NSColor(calibratedRed: 0.79, green: 0.6, blue: 0.38, alpha: 1)
        let plaster = NSColor(calibratedRed: 0.95, green: 0.91, blue: 0.84, alpha: 1)
        let walnut = NSColor(calibratedRed: 0.27, green: 0.19, blue: 0.13, alpha: 1)
        let w = Float(r.width) * Self.k, d = Float(r.height) * Self.k
        let c = world(CGPoint(x: r.midX, y: r.midY))
        root.addChild(box([w, 0.04, d], oak, at: c + [0, -0.02, 0]))
        root.addChild(box([w + 2 * t, wallH, t], plaster, at: [c.x, wallH / 2, c.z - d / 2 - t / 2]))
        root.addChild(box([w + 2 * t, 0.03, t + 0.01], walnut, at: [c.x, wallH, c.z - d / 2 - t / 2]))
        for (x, outer) in [(c.x - w / 2 - t / 2, office.side == .left), (c.x + w / 2 + t / 2, office.side == .right)] {
            let h = outer ? wallH : cap
            root.addChild(box([t, h, d], outer ? plaster : walnut, at: [x, h / 2, c.z]))
        }
        root.addChild(box([w + 2 * t, cap, t], walnut, at: [c.x, cap / 2, c.z + d / 2 + t / 2]))
        // Windows in the back wall, a warm glow behind the glass.
        for i in 0..<3 {
            let x = c.x - w * 0.3 + Float(i) * w * 0.18
            let pane = ModelEntity(mesh: .generatePlane(width: w * 0.14, height: wallH * 0.45), materials: [UnlitMaterial(color: NSColor(calibratedRed: 1, green: 0.93, blue: 0.75, alpha: 1))])
            pane.position = [x, wallH * 0.58, c.z - d / 2 + 0.002]
            root.addChild(pane)
        }

        // Desks from the plan's workstations, every piece sized from the plan's own rects.
        for ws in plan.workstations where ws.office == office.unit.id {
            let desk = CGRect(x: ws.rect.minX + 4, y: ws.rect.minY + 8, width: 148, height: 62)
            let deskTop: Float = 0.74
            if let e = await place("desk", cache: &cache, width: Float(desk.width) * Self.k, at: world(CGPoint(x: desk.midX, y: desk.midY))) {
                root.addChild(e)
            }
            let apps = ws.agent.flatMap { id in fleet.agents.first { $0.id == id } }.map { look.desk(for: $0).apps.count } ?? 1
            for (i, m) in OfficeGeometry.monitors(ws, count: apps).enumerated() {
                let p = world(CGPoint(x: m.rect.midX, y: desk.minY + 14), y: deskTop)
                if let e = await place("computerScreen", cache: &cache, width: Float(m.rect.width) * Self.k * 1.1, at: p, turn: Float(i == 0 ? 1 : -1) * (apps > 1 ? 0.12 : 0)) {
                    root.addChild(e)
                }
            }
            if let e = await place("computerKeyboard", cache: &cache, width: 0.42, at: world(CGPoint(x: desk.midX, y: desk.midY + 6), y: deskTop)) { root.addChild(e) }
            if let e = await place("lampRoundTable", cache: &cache, width: 0.2, at: world(CGPoint(x: desk.minX + 14, y: desk.minY + 14), y: deskTop)) { root.addChild(e) }
            // Kenney's models face +z (the viewer): the chair turns to the desk, its back to us.
            if let e = await place("chairDesk", cache: &cache, width: 0.5, at: world(ws.seat), turn: .pi) { root.addChild(e) }
            if let e = await place("trashcan", cache: &cache, width: 0.26, at: world(CGPoint(x: desk.maxX - 6, y: desk.maxY + 24))) { root.addChild(e) }
        }
        if let e = await place("pottedPlant", cache: &cache, width: 0.42, at: world(CGPoint(x: r.maxX - 40, y: r.minY + 30))) { root.addChild(e) }
        if let e = await place("bookcaseOpen", cache: &cache, width: 0.9, at: world(CGPoint(x: r.minX + 70, y: r.minY + 20))) { root.addChild(e) }

        // People: seated at their desks, typing; one scripted walk behind the desks (occlusion),
        // one on a real FloorPlan route.
        let height: Float = Float(Studio3DSpike.env["STORMO_3D_HEIGHT"] ?? "") ?? 0.8
        let people = Studio3DSpike.env["STORMO_3D_NOPEOPLE"] != nil ? [] : (byUnit[office.unit.id] ?? [])
        for a in people {
            guard let ws = plan.workstation(of: a.id), let e = await person(a.id, sprite: look.sprite(for: a), clip: "sit", height: height) else { continue }
            e.position = world(ws.seat, y: 0.1)
            e.orientation = simd_quatf(angle: .pi, axis: [0, 1, 0])
            root.addChild(e)
            addPlate(a.name, on: e, lift: height + 0.15)
        }
        let deskTops = plan.workstations.filter { $0.office == office.unit.id }.map(\.rect.minY)
        if let first = people.first, let walker = await person("\(first.id)-walk", sprite: look.sprite(for: first), clip: "walk", height: height) {
            let y = (deskTops.min() ?? r.midY) - 4
            let a = world(CGPoint(x: r.minX + 40, y: y)), b = world(CGPoint(x: r.maxX - 40, y: y))
            walker.position = a
            walker.orientation = simd_quatf(angle: .pi / 2, axis: [0, 1, 0])
            root.addChild(walker)
            addPlate("\(first.name) (behind the desk)", on: walker, lift: height + 0.15)
            walker.move(to: Transform(scale: walker.scale, rotation: walker.orientation, translation: b), relativeTo: nil, duration: 9, timingFunction: .linear)
        }
        if let second = people.dropFirst().first ?? people.first, let spot = plan.spot("window", for: second.id),
           let route = plan.path(for: second.id, to: spot),
           let walker = await person("\(second.id)-route", sprite: look.sprite(for: second), clip: "walk", height: height) {
            root.addChild(walker)
            Task { @MainActor in await self.walk(walker, along: route) }
        }
        // Extra walkers for cost numbers: STORMO_3D_CROWD=n.
        let crowd = Int(Studio3DSpike.env["STORMO_3D_CROWD"] ?? "") ?? 0
        for i in 0..<crowd {
            guard let a = fleet.agents[safe: i % max(1, fleet.agents.count)],
                  let walker = await person("crowd-\(i)", sprite: look.sprite(for: a), clip: i.isMultiple(of: 2) ? "walk" : "idle", height: height) else { continue }
            walker.position = world(CGPoint(x: r.minX + 40 + CGFloat(i) * (r.width - 80) / CGFloat(max(1, crowd)), y: r.maxY - 30))
            root.addChild(walker)
        }

        // The sun by the hour: warm and low at the ends of the day, blue and dim at night, with
        // desk lamps then.
        let hour = Int(Studio3DSpike.env["STORMO_OFFICE_HOUR"] ?? "") ?? Calendar.current.component(.hour, from: Date())
        let day = (7..<19).contains(hour)
        let sun = DirectionalLight()
        sun.light.color = day ? NSColor(calibratedRed: 1, green: 0.92, blue: 0.8, alpha: 1) : NSColor(calibratedRed: 0.55, green: 0.62, blue: 0.9, alpha: 1)
        sun.light.intensity = day ? 3200 : 500
        if Studio3DSpike.env["STORMO_3D_NOSHADOW"] == nil {
            sun.shadow = DirectionalLightComponent.Shadow(maximumDistance: 45, depthBias: 1)
        }
        sun.look(at: c, from: c + (day ? [-4, 6, -1.5] : [2, 6, 3]), relativeTo: nil)
        root.addChild(sun)
        if !day {
            for ws in plan.workstations where ws.office == office.unit.id {
                let lamp = PointLight()
                lamp.light.color = NSColor(calibratedRed: 1, green: 0.78, blue: 0.5, alpha: 1)
                lamp.light.intensity = 9000
                lamp.light.attenuationRadius = 2.2
                lamp.position = world(CGPoint(x: ws.rect.minX + 18, y: ws.rect.minY + 22), y: 1.1)
                root.addChild(lamp)
            }
        }
        let aspect = Float(max(1, bounds.height) / max(1, bounds.width))
        addCamera(root, target: c + [0, 0.3, 0], halfHeight: max(w * 0.56 * aspect, d * 0.62), pitch: [0, 5, 4])
        // The sky's light: full by day, a fraction at night (the lamps carry the desks).
        environment.lighting.intensityExponent = day ? 0 : -2.2
        print("3d-room: \(office.unit.id) \(people.count) people, built in \(String(format: "%.2f", Date().timeIntervalSince(started))) s, hour \(hour)")

        // Self-check: a click on each seated person resolves to them.
        try? await Task.sleep(for: .seconds(2))
        for a in people {
            guard let e = root.findEntity(named: "agent:\(a.id)"),
                  let p = project(e.position(relativeTo: nil) + [0, height * 0.7, 0]) else { continue }
            print("3d-click-check: \(a.id) -> \(agent(at: p) ?? "nothing")")
        }
    }

    /// Walks a person along floor points at a steady pace, facing the way they go, looping.
    private func walk(_ e: Entity, along route: [CGPoint]) async {
        let pts = route.map { world($0) }
        guard pts.count > 1 else { return }
        while e.parent != nil {
            e.position = pts[0]
            for (a, b) in zip(pts, pts.dropFirst()) {
                let dir = b - a, len = simd_length(dir)
                guard len > 0.01 else { continue }
                // The models face +z: turn them to face the way they walk.
                let rot = simd_quatf(angle: atan2(dir.x, dir.z), axis: [0, 1, 0])
                e.orientation = rot
                e.move(to: Transform(scale: e.scale, rotation: rot, translation: b), relativeTo: nil, duration: TimeInterval(len / 0.9), timingFunction: .linear)
                try? await Task.sleep(for: .seconds(Double(len / 0.9)))
            }
        }
    }
}

private extension Array {
    subscript(safe i: Int) -> Element? { indices.contains(i) ? self[i] : nil }
}
#endif
