import AppKit
import RealityKit
import StormoKit

/// The whole floor in 3D, from the FloorPlan: every office, the halls, the server room behind glass
/// and the lobby, with everyone at their desk. Inner back walls are lower than the building's own:
/// in a cutaway a room's back wall hides the south strip of the room above it.
extension Studio3DRenderView {
    /// Metres between storeys: Exploded Floors shows the gap, the other angles one storey at a time.
    static let storey: Float = 5

    /// The hallways' width (points): about a metre, two people can pass (the 2D floor's are narrower).
    static let hall: CGFloat = 100
    /// A monitor's face on its model's glass (Kenney's computerScreen): the share of the model's width
    /// and height it covers (the height along the glass), its centre's height, and the glass's lean
    /// back (radians). The glass sits halfway into the model's depth (the stand's foot reaches
    /// further forward), recessed 0.004 behind the bezel, so the face stands just off it.
    static let screenFace = (width: Float(0.96), height: Float(0.79), lift: Float(0.583), lean: Float(0.14), standOff: Float(0.002))

    func building(fleet: Fleet, look: OfficeLook) async {
        let started = Date()
        let generation = beginBuild()
        let hour = Studio3DSpike.hour()
        let day = Studio3DSpike.isDay()
        let floors = Studio3DSpike.floors(look: look, fleet: fleet)
        var cache: [String: Entity] = [:]
        var plates: [(String, Entity, Float)] = []
        let stage = Entity()
        var plans: [FloorPlan] = []
        var agentFloor: [String: Int] = [:]
        var rooms: [Studio3DMetal.Room] = []
        var live: Studio3DLive!
        // Each storey planned on its own, then all again to their shared outline: they stack.
        func planned(_ i: Int, _ footprint: FloorPlan.Footprint?) -> FloorPlan {
            let ids = floors[i]
            return FloorPlan(units: fleet.units.filter { ids.contains($0.id) }, agents: fleet.agents.filter { ids.contains($0.unit) }, look: look,
                             fitting: 1.8, shapes: OfficeStyle.studio.shapes, wallReserve: OfficeStyle.studio.wallReserve, racksAtBackWall: true,
                             storey: .init(index: i, count: floors.count), footprint: footprint, hall: Self.hall)
        }
        let natural = floors.indices.map { planned($0, nil) }
        let outline = natural.dropFirst().reduce(natural[0].footprint) { $0.union($1.footprint) }
        var storeys: [Entity] = []
        for (i, ids) in floors.enumerated() {
            let agents = fleet.agents.filter { ids.contains($0.unit) }
            var plan = floors.count > 1 ? planned(i, outline) : natural[i]
            if live == nil { live = Studio3DLive(plan: plan, k: Self.k) }  // the ground floor's: the robot's
            for a in agents { agentFloor[a.id] = i }
            let storey = Entity()
            storey.name = "floor:\(i)"
            storey.position = [0, Float(i) * Self.storey, 0]
            stage.addChild(storey)
            storeys.append(storey)
            rooms += Self.rooms(of: plan, floor: i)
            await buildStorey(plan, index: i, fleet: fleet, look: look, day: day, into: storey, cache: &cache, plates: &plates, live: live)
            // People walk round the furniture as it was built here, not as the 2D floor draws it.
            plan.obstacles = obstacles(on: storey, plan: plan, live: live)
            plans.append(plan)
            if i == 0 { live.plan = plan }
            for a in agents { live.plans[a.id] = plan }
        }
        if let at = plans[0].stairs { stairs(at, storeys: storeys) }
        let plan = plans[0]
        let k = Self.k
        let fullH: Float = 1.6
        // Light.
        let center = world(CGPoint(x: plan.size.width / 2, y: plan.size.height / 2))
        let sun = DirectionalLight()
        sun.light.color = day ? NSColor(calibratedRed: 1, green: 0.9, blue: 0.75, alpha: 1) : NSColor(calibratedRed: 0.55, green: 0.62, blue: 0.9, alpha: 1)
        sun.light.intensity = day ? 3600 : 700
        let distance = Float(Studio3DSpike.env["STORMO_3D_DISTANCE"] ?? "") ?? 45
        if Studio3DSpike.env["STORMO_3D_NOSHADOW"] == nil {
            sun.shadow = DirectionalLightComponent.Shadow(maximumDistance: distance + 20, depthBias: 1)
        }
        sun.look(at: center, from: center + (day ? [-2.5, 8.5, -3.2] : [2, 6, 3]), relativeTo: nil)
        stage.addChild(sun)

        // Every clip each model needs, loaded once (a clip plays on any entity of its skeleton).
        for model in Set(live.people.values.map(\.model)) {
            for clip in ["sit", "walk", "idle", "holding-right"] {
                if let e = await load("people/\(model)-\(clip).usdz"), let a = e.availableAnimations.first { live.clips["\(model)/\(clip)"] = a }
            }
        }
        for clip in ["idle", "walk"] {
            if let e = await load("people/robot-\(clip).usdz"), let a = e.availableAnimations.first { live.clips["robot/\(clip)"] = a }
        }

        guard isCurrent(generation) else { return }
        self.live = live
        if Studio3DSpike.env["STORMO_3D_NOANIM"] != nil {
            for (e, _) in live.people.values { e.stopAllAnimations() }
        } else { onFrame = { [weak self] _ in
            guard let self, let fleet = self.latestFleet, let live = self.live else { return }
            live.tick(fleet: fleet, now: Int64(Date().timeIntervalSince1970 * 1000) + self.clockOffset)
        } }
        sky(day: day)
        root.addChild(stage)
        if Studio3DSpike.metal {
            startMetal(day: day)
            engine?.rooms = rooms
        }
        for (text, e, lift) in plates { addPlate(text, on: e, lift: lift) }
        _ = distance
        builtDay = day
        latestLook = look
        self.agentFloor = agentFloor
        floorBounds = plans.enumerated().map { i, p in
            let y = Float(i) * Self.storey
            return (min: [0, y, -0.2], max: [Float(p.size.width) * k, y + fullH, Float(p.size.height) * k])
        }
        applyFloors(reframe: false)
        print("3d-building: \(plans.count) floors, \(plans.map(\.offices.count).reduce(0, +)) offices, \(fleet.agents.count) people, built in \(String(format: "%.2f", Date().timeIntervalSince(started))) s, hour \(hour)")
    }

    /// What stands in a walk's way on a storey, as built: its furniture, desks, chairs and plants
    /// (not its floors and walls, rugs, things on desks or on the walls, or the people), and the stairs.
    private func obstacles(on storey: Entity, plan: FloorPlan, live: Studio3DLive) -> [CGRect] {
        let movers = Set(live.people.values.map { ObjectIdentifier($0.entity) } + [live.robot].compactMap { $0.map(ObjectIdentifier.init) })
        let k = Self.k
        let standing: [CGRect] = storey.children.compactMap { e in
            guard !movers.contains(ObjectIdentifier(e)) else { return nil }
            let b = e.visualBounds(relativeTo: storey)
            guard b.min.y < 0.3, b.extents.y > 0.12, max(b.extents.x, b.extents.z) < 2.6 else { return nil }
            return CGRect(x: CGFloat(b.min.x / k), y: CGFloat(b.min.z / k), width: CGFloat(b.extents.x / k), height: CGFloat(b.extents.z / k))
        }
        return standing + [plan.stairs].compactMap { $0 }
    }

    /// The spiral stairs between storeys (FloorPlan.stairs, the same place on each): walnut treads
    /// round a steel newel, a baluster at each. A flight's lower part, up to the walls' height,
    /// belongs to the storey it leaves; the rest to the one it reaches (greyed with it, and seen
    /// through its stairwell, which a low rail guards).
    private func stairs(_ at: CGRect, storeys: [Entity]) {
        let k = Self.k, wallTop: Float = 1.6
        let c = world(CGPoint(x: at.midX, y: at.midY))
        let radius = Float(at.width) * k / 2 - 0.04
        // Whole turns, so a flight arrives facing the lobby, the way it set off and the side the
        // stairwell's rail leaves open.
        let steps = Int((Self.storey / 0.125).rounded()), rise = Self.storey / Float(steps)
        let turn = 2 * 2 * Float.pi / Float(steps)
        let tread = flat("#6b4a31", roughness: 0.6), steel = flat("#3a3d40", roughness: 0.35)
        for i in 0..<(storeys.count - 1) {
            func parent(_ y: Float) -> (Entity, Float) { y <= wallTop ? (storeys[i], y) : (storeys[i + 1], y - Self.storey) }
            for j in 0..<steps {
                let y = Float(j + 1) * rise
                let a = Float(j) * turn
                let (into, ly) = parent(y)
                let dir = SIMD3<Float>(cos(a), 0, sin(a))
                let step = box([radius - 0.05, 0.035, 0.19], tread, at: c + dir * (0.05 + (radius - 0.05) / 2) + [0, ly - 0.0175, 0])
                step.orientation = simd_quatf(angle: -a, axis: [0, 1, 0])
                into.addChild(step)
                into.addChild(box([0.014, 0.45, 0.014], steel, at: c + dir * (radius - 0.02) + [0, ly + 0.225, 0]))
            }
            // The newel, in the two parts.
            storeys[i].addChild(box([0.06, wallTop, 0.06], steel, at: c + [0, wallTop / 2, 0]))
            let rest = Self.storey - wallTop
            storeys[i + 1].addChild(box([0.06, rest, 0.06], steel, at: c + [0, -rest / 2, 0]))
            // The rail round the stairwell above, open towards the lobby.
            let w = Float(at.width) * k, h: Float = 0.5
            let edges: [(SIMD3<Float>, SIMD3<Float>)] = [([w, 0.03, 0.03], [0, h, -w / 2]), ([w, 0.03, 0.03], [0, h, w / 2]),
                                                         ([0.03, 0.03, w], [-w / 2, h, 0])]
            for (size, off) in edges { storeys[i + 1].addChild(box(size, steel, at: c + off)) }
            for off: SIMD3<Float> in [[-w / 2, h / 2, -w / 2], [-w / 2, h / 2, w / 2], [w / 2, h / 2, -w / 2], [w / 2, h / 2, w / 2]] {
                storeys[i + 1].addChild(box([0.03, h, 0.03], steel, at: c + off))
            }
        }
    }

    /// A storey's rooms for the ceiling lights: offices (lit for their unit), the lobby and the
    /// halls (lit while anyone on the floor is in), the server room (always).
    static func rooms(of plan: FloorPlan, floor: Int) -> [Studio3DMetal.Room] {
        let y = Float(floor) * storey
        func box(_ r: CGRect) -> (SIMD3<Float>, SIMD3<Float>) {
            ([Float(r.minX) * k, y - 0.05, Float(r.minY) * k], [Float(r.maxX) * k, y + 1.75, Float(r.maxY) * k])
        }
        var out: [Studio3DMetal.Room] = []
        for o in plan.offices {
            let (lo, hi) = box(o.rect)
            out.append(.init(min: lo, max: hi, kind: .office(OfficeLook.baseUnit(o.unit.id)), floor: floor))
        }
        for r in [plan.lobby] + Array(plan.halls.values) {
            let (lo, hi) = box(r)
            out.append(.init(min: lo, max: hi, kind: .common, floor: floor))
        }
        if plan.hasServerRoom {
            let (lo, hi) = box(plan.server)
            out.append(.init(min: lo, max: hi, kind: .server, floor: floor))
        }
        return out
    }

    /// A room's accessories (office.units.<unit>.decor, or its mood's), each in the first free spot
    /// of its kind: by the walls and in the corners for furniture, the open middle for a rug and a
    /// coffee table. Soft furnishings take the mood's accent.
    private func furnish(_ o: FloorPlan.Office, plan: FloorPlan, look: OfficeLook, avoid: [CGRect], into stage: Entity,
                         cache: inout [String: Entity]) async {
        let r = o.rect
        let accent = look.accent(unit: o.unit.id)
        var taken = avoid
        // The hall side's door stays clear.
        taken.append(o.door.insetBy(dx: -70, dy: -30))
        struct Spot { var p: CGPoint; var turn: Float }
        let inset: CGFloat = 46
        let byWalls: [Spot] = [
            Spot(p: CGPoint(x: r.maxX - inset, y: r.minY + inset), turn: 0),            // back corners
            Spot(p: CGPoint(x: r.minX + inset, y: r.minY + inset), turn: 0),
            Spot(p: CGPoint(x: r.minX + r.width * 0.5, y: r.minY + 40), turn: 0),       // back wall
            Spot(p: CGPoint(x: r.minX + 40, y: r.midY), turn: .pi / 2),                  // side walls
            Spot(p: CGPoint(x: r.maxX - 40, y: r.midY), turn: -.pi / 2),
            Spot(p: CGPoint(x: r.minX + inset, y: r.maxY - inset), turn: .pi),          // front corners
            Spot(p: CGPoint(x: r.maxX - inset, y: r.maxY - inset), turn: .pi),
            Spot(p: CGPoint(x: r.minX + r.width * 0.25, y: r.minY + 40), turn: 0),
            Spot(p: CGPoint(x: r.minX + r.width * 0.75, y: r.minY + 40), turn: 0),
        ]
        let middle: [Spot] = [CGPoint(x: r.midX, y: r.midY), CGPoint(x: r.minX + r.width * 0.3, y: r.maxY - r.height * 0.3),
                              CGPoint(x: r.maxX - r.width * 0.3, y: r.maxY - r.height * 0.3), CGPoint(x: r.midX, y: r.maxY - r.height * 0.28)]
            .map { Spot(p: $0, turn: 0) }
        func free(_ spots: [Spot], size: CGSize) -> Spot? {
            spots.first { s in
                let box = CGRect(x: s.p.x - size.width / 2, y: s.p.y - size.height / 2, width: size.width, height: size.height)
                return r.insetBy(dx: 8, dy: 8).contains(box) && !taken.contains { $0.intersects(box) }
            }
        }
        var shelf: SIMD3<Float>?
        for item in look.decor(unit: o.unit.id) {
            let (model, size, width, soft, centre): (String, CGSize, Float?, Bool, Bool) = switch item {
            case "plant": ("pottedPlant", CGSize(width: 40, height: 40), nil, false, false)
            case "plants": ("plantSmall1", CGSize(width: 70, height: 40), 0.25, false, false)
            case "rug": ("rugRectangle", CGSize(width: 170, height: 110), 1.6, true, true)
            case "sofa": ("loungeSofa", CGSize(width: 150, height: 75), 1.3, true, false)
            case "armchair": ("chairCushion", CGSize(width: 60, height: 60), 0.55, true, false)
            case "bookshelf": ("bookcaseClosedWide", CGSize(width: 120, height: 40), 1.1, false, false)
            case "books": ("books", CGSize(width: 30, height: 30), 0.3, false, false)
            case "floor-lamp": ("lampRoundFloor", CGSize(width: 34, height: 34), 0.3, false, false)
            case "side-table": ("sideTable", CGSize(width: 46, height: 46), 0.45, false, false)
            case "coffee-table": ("tableCoffee", CGSize(width: 90, height: 55), 0.8, false, true)
            case "bin": ("trashcan", CGSize(width: 26, height: 26), 0.25, false, false)
            default: ("", .zero, nil, false, false)
            }
            guard !model.isEmpty else { continue }
            // Books sit on the bookshelf when there is one.
            if item == "books", let top = shelf {
                _ = await place("books", cache: &cache, in: stage, at: top, width: 0.3)
                continue
            }
            if item == "plants" {
                guard let s = free(byWalls, size: size) else { continue }
                taken.append(CGRect(x: s.p.x - size.width / 2, y: s.p.y - size.height / 2, width: size.width, height: size.height))
                for (i, name) in ["plantSmall1", "plantSmall2", "plantSmall3"].enumerated() {
                    _ = await place(name, cache: &cache, in: stage, at: world(s.p) + [Float(i - 1) * 0.22, 0, 0], width: 0.22)
                }
                continue
            }
            // Each spot in turn, as the model really stands there (turned, at its own size): pushed
            // up to the walls, kept off the desks, the door and what is already in the room.
            var placed: Entity?
            for s in centre ? middle : byWalls {
                guard let e = await place(model, cache: &cache, in: stage, at: world(s.p), turn: s.turn, width: width) else { break }
                if keep(e, inside: r.insetBy(dx: 6, dy: 6)), !taken.contains(where: { $0.intersects(planBounds(e)) }) {
                    placed = e
                    break
                }
                e.removeFromParent()
            }
            guard let e = placed else { continue }
            if item != "rug" { taken.append(planBounds(e)) }  // a rug lies under things; everything else claims its spot
            if soft { tint(e, accent) }
            if item == "bookshelf" {
                let b = e.visualBounds(relativeTo: stage)
                shelf = [b.center.x, b.max.y, b.center.z]
            }
        }
    }

    /// How many pictures hang in the room (its own office, not its head's).
    private func framedCount(_ o: FloorPlan.Office, _ look: OfficeLook) -> Int {
        OfficeLook.baseUnit(o.unit.id) == o.unit.id ? look.frameCount(unit: o.unit.id) : 0
    }

    /// A top-row office's windows: three, fewer as pictures take the wall.
    static func panes(framing count: Int) -> Int { count == 0 ? 3 : count == 1 ? 2 : 1 }

    /// The stretch of back wall (x, world metres) the pictures take: after the windows in a top-row
    /// office, from the left in the others; up to the wall art. Nil when too short to hang any.
    static func frameStretch(_ o: FloorPlan.Office, top: Bool, panes: Int) -> (from: Float, to: Float)? {
        let w = Float(o.rect.width) * k, cx = Float(o.rect.midX) * k
        let artLeft = cx + w * 0.27 - 0.56
        let windowsEnd = cx - w * 0.36 + Float(panes) * (min(0.7, w * 0.13) + w * 0.05) - w * 0.05
        let from = top ? windowsEnd + 0.12 : cx - w / 2 + 0.22, to = artLeft - 0.1
        return to - from > 0.25 ? (from, to) : nil
    }

    /// A room's pictures (office.units.<unit>.frames) on its back wall, the one the floor is seen
    /// against, in thin walnut frames: between the windows and the wall art in a top-row office (it
    /// keeps two windows then), along the low wall left of the art in the others.
    private func hangFrames(_ o: FloorPlan.Office, look: OfficeLook, top: Bool, into stage: Entity) async {
        let count = look.frameCount(unit: o.unit.id)
        guard count > 0 else { return }
        let k = Self.k
        let w = Float(o.rect.width) * k, d = Float(o.rect.height) * k
        let cx = Float(o.rect.midX) * k, cz = Float(o.rect.midY) * k
        guard let (from, to) = Self.frameStretch(o, top: top, panes: Self.panes(framing: count)) else { return }
        let slot = (to - from) / Float(count)
        let maxW = min(0.5, slot * 0.82), maxH: Float = top ? 0.42 : 0.3
        let y: Float = top ? 1.05 : 0.5
        let face = cz - d / 2
        for n in 0..<count {
            guard let image = frameImages["\(OfficeLook.baseUnit(o.unit.id))/\(n)"],
                  let cg = image.cgImage(forProposedRect: nil, context: nil, hints: nil),
                  let tex = try? await TextureResource(image: cg, options: .init(semantic: .color)) else { continue }
            let aspect = Float(cg.width) / Float(max(1, cg.height))
            var pw = maxW, ph = maxW / aspect
            if ph > maxH { ph = maxH; pw = ph * aspect }
            var m = PhysicallyBasedMaterial()
            m.baseColor = .init(texture: .init(tex))
            m.roughness = .init(floatLiteral: 0.6)
            let x = from + slot * (Float(n) + 0.5)
            stage.addChild(box([pw + 0.05, ph + 0.05, 0.025], flat("#4a3424", roughness: 0.6), at: [x, y, face + 0.0125]))
            let picture = ModelEntity(mesh: .generatePlane(width: pw, height: ph), materials: [m])
            picture.position = [x, y, face + 0.03]  // just proud of the frame's face
            stage.addChild(picture)
        }
    }

    /// One storey from its plan, into `stage` (the storey's own entity, at its height).
    private func buildStorey(_ plan: FloorPlan, index: Int, fleet: Fleet, look: OfficeLook, day: Bool, into stage: Entity,
                             cache: inout [String: Entity], plates: inout [(String, Entity, Float)], live: Studio3DLive) async {
        let fullH: Float = 1.6, innerH: Float = 0.9, cap: Float = 0.16, t: Float = 0.1
        let plaster = flat("#f1e7d4"), walnut = flat("#4a3424", roughness: 0.6), trim = flat("#8f6a47", roughness: 0.6)
        let slateWall = flat("#2d3138")
        let k = Self.k
        func rect3(_ r: CGRect) -> (c: SIMD3<Float>, w: Float, d: Float) {
            (world(CGPoint(x: r.midX, y: r.midY)), Float(r.width) * k, Float(r.height) * k)
        }
        func floorPlane(_ r: CGRect, _ kind: String) {
            let (c, w, d) = rect3(r)
            let f = ModelEntity(mesh: .generatePlane(width: w, depth: d), materials: [floorMaterial(kind, tiles: [w / 2, d / 2])])
            f.position = c
            stage.addChild(f)
        }
        /// A floor with a hole cut through it (the stairwell): the strips around the hole.
        func floorPlane(_ r: CGRect, _ kind: String, hole: CGRect) {
            let strips = [CGRect(x: r.minX, y: r.minY, width: r.width, height: hole.minY - r.minY),
                          CGRect(x: r.minX, y: hole.maxY, width: r.width, height: r.maxY - hole.maxY),
                          CGRect(x: r.minX, y: hole.minY, width: hole.minX - r.minX, height: hole.height),
                          CGRect(x: hole.maxX, y: hole.minY, width: r.maxX - hole.maxX, height: hole.height)]
            for s in strips where s.width > 0.5 && s.height > 0.5 { floorPlane(s, kind) }
        }
        /// A wall along x at depth z (the run from x0 to x1), with gaps; height h.
        func wallX(_ x0: Float, _ x1: Float, z: Float, h: Float, _ m: RealityKit.Material, gaps: [ClosedRange<Float>] = []) {
            var x = x0
            for g in gaps.sorted(by: { $0.lowerBound < $1.lowerBound }) + [x1...x1] {
                let end = min(g.lowerBound, x1)
                if end - x > 0.01 { stage.addChild(box([end - x, h, t], m, at: [(x + end) / 2, h / 2, z])) }
                x = max(x, g.upperBound)
            }
        }
        /// A wall along z at x (from z0 to z1), with gaps.
        func wallZ(_ z0: Float, _ z1: Float, x: Float, h: Float, _ m: RealityKit.Material, gaps: [ClosedRange<Float>] = []) {
            var z = z0
            for g in gaps.sorted(by: { $0.lowerBound < $1.lowerBound }) + [z1...z1] {
                let end = min(g.lowerBound, z1)
                if end - z > 0.01 { stage.addChild(box([t, h, end - z], m, at: [x, h / 2, (z + end) / 2])) }
                z = max(z, g.upperBound)
            }
        }
        /// The building's own back wall: open windows, a bright ground behind seen through them.
        func windowWall(_ r: CGRect, panes: Int) {
            let (c, w, d) = rect3(r)
            let back = c.z - d / 2 - t / 2
            let sill: Float = 0.75, head: Float = 1.35, paneW = min(0.7, w * 0.13), gap = w * 0.05
            let start = c.x - w * 0.36
            var x = c.x - w / 2 - t / 2
            for i in 0..<panes {
                let px = start + Float(i) * (paneW + gap)
                stage.addChild(box([px - x, fullH, t], plaster, at: [(x + px) / 2, fullH / 2, back]))
                stage.addChild(box([paneW, sill, t], plaster, at: [px + paneW / 2, sill / 2, back]))
                stage.addChild(box([paneW, fullH - head, t], plaster, at: [px + paneW / 2, (head + fullH) / 2, back]))
                stage.addChild(box([paneW + 0.06, 0.04, t + 0.04], trim, at: [px + paneW / 2, sill, back]))
                x = px + paneW
            }
            stage.addChild(box([c.x + w / 2 + t / 2 - x, fullH, t], plaster, at: [(x + c.x + w / 2 + t / 2) / 2, fullH / 2, back]))
            stage.addChild(box([w + t, 0.04, t + 0.02], walnut, at: [c.x, fullH, back]))
            let outside = ModelEntity(mesh: .generatePlane(width: w, depth: 1.1), materials: [UnlitMaterial(color: day ? NSColor(calibratedRed: 1, green: 0.95, blue: 0.82, alpha: 1) : NSColor(calibratedRed: 0.12, green: 0.15, blue: 0.28, alpha: 1))])
            outside.position = [c.x, -0.02, back - t / 2 - 0.55]
            outside.components.set(DynamicLightShadowComponent(castsShadow: false))
            stage.addChild(outside)
        }
        /// A room name as a plate at the top-left of its back wall.
        func roomLabel(_ name: String, _ r: CGRect, wallHeight: Float) {
            let anchor = Entity()
            anchor.position = world(CGPoint(x: r.minX + 60, y: r.minY), y: 0)
            stage.addChild(anchor)
            plates.append((name.uppercased(), anchor, wallHeight + 0.05))
        }

        // The building's ground and halls.
        for hall in plan.halls.values { floorPlane(hall, "slate") }

        // Offices.
        for o in plan.offices {
            let r = o.rect
            let (c, w, d) = rect3(r)
            floorPlane(r, look.floor(unit: o.unit.id))
            let top = o.row == 0
            if top { windowWall(r, panes: Self.panes(framing: framedCount(o, look))) } else {
                stage.addChild(box([w + t, innerH, t], plaster, at: [c.x, innerH / 2, c.z - d / 2 - t / 2]))
                stage.addChild(box([w + t, 0.03, t + 0.02], walnut, at: [c.x, innerH, c.z - d / 2 - t / 2]))
            }
            let wallH = top ? fullH : innerH
            if let art = wallArt(o.wall, hue: o.hue, size: CGSize(width: 112, height: 56)) {
                art.position = [c.x + w * 0.27, min(wallH - 0.36, 1.05), c.z - d / 2 + 0.004]
                stage.addChild(art)
            }
            // The outer side wall is full height; the hall side a low cap with the door.
            let outerX = o.side == .left ? c.x - w / 2 - t / 2 : c.x + w / 2 + t / 2
            let hallX = o.side == .left ? c.x + w / 2 + t / 2 : c.x - w / 2 - t / 2
            wallZ(c.z - d / 2, c.z + d / 2, x: outerX, h: wallH, plaster)
            let door = Float(o.door.minY) * k...Float(o.door.maxY) * k
            wallZ(c.z - d / 2, c.z + d / 2, x: hallX, h: cap, walnut, gaps: [door])
            if o.row + o.span == (plan.offices.filter { $0.side == o.side }.map { $0.row + $0.span }.max() ?? 1) {
                stage.addChild(box([w + t, cap, t], walnut, at: [c.x, cap / 2, c.z + d / 2 + t / 2]))
            }
            roomLabel(look.shortName(o.unit.name), r, wallHeight: wallH)
            let deskRects = plan.workstations.filter { r.intersects($0.rect) }.map { $0.rect.insetBy(dx: -18, dy: -24) }
            let zoneRects = plan.zones.filter { r.intersects($0.rect) }.map { $0.rect.insetBy(dx: -10, dy: -10) }
            // The wall strip the pictures hang on stays clear of furniture standing in front of them.
            let pictures = Self.frameStretch(o, top: top, panes: Self.panes(framing: framedCount(o, look))).map { s in
                [CGRect(x: CGFloat(s.from / Self.k), y: r.minY, width: CGFloat((s.to - s.from) / Self.k), height: 70)]
            } ?? []
            await furnish(o, plan: plan, look: look, avoid: deskRects + zoneRects + (framedCount(o, look) > 0 ? pictures : []), into: stage, cache: &cache)
            if OfficeLook.baseUnit(o.unit.id) == o.unit.id {
                await hangFrames(o, look: look, top: top, into: stage)
            }
        }

        // Zones: a reading corner, a huddle table, a lounge, a photo studio.
        for z in plan.zones {
            let p = world(CGPoint(x: z.rect.midX, y: z.rect.midY))
            switch z.kind {
            case .library:
                _ = await place("bookcaseClosedWide", cache: &cache, in: stage, at: p + [0, 0, -0.35], width: 1.2)
                if let e = await place("chairCushion", cache: &cache, in: stage, at: p + [0.35, 0, 0.3], turn: .pi * 0.8, width: 0.55) { tint(e, "#9a5b34") }
                _ = await place("lampRoundFloor", cache: &cache, in: stage, at: p + [-0.4, 0, 0.25], width: 0.3)
            case .huddle:
                _ = await place("tableRound", cache: &cache, in: stage, at: p, width: 0.9)
                for (i, a) in [Float(0), .pi / 2, .pi, .pi * 1.5].enumerated() where i < 3 {
                    _ = await place("chair", cache: &cache, in: stage, at: p + [sin(a) * 0.6, 0, cos(a) * 0.6], turn: a + .pi, width: 0.42)
                }
            case .lounge:
                if let e = await place("rugRectangle", cache: &cache, in: stage, at: p, width: 1.9) { tint(e, "#8d3b2f") }
                // The coffee table in front of the sofa (its chaise included), not under it.
                if let e = await place("loungeSofaLong", cache: &cache, in: stage, at: p + [0, 0, -0.22], width: 1.6) {
                    tint(e, "#7b4a30")
                    _ = await place("tableCoffee", cache: &cache, in: stage, at: [p.x, p.y, e.visualBounds(relativeTo: stage).max.z + 0.26])
                }
            case .studio:
                // A paper backdrop sweep and a softbox on a stand.
                let paper = flat("#f6f2ea", roughness: 0.95)
                stage.addChild(box([1.2, 1.3, 0.04], paper, at: p + [-0.1, 0.65, -0.45]))
                stage.addChild(box([1.2, 0.02, 0.8], paper, at: p + [-0.1, 0.01, -0.05]))
                stage.addChild(box([0.03, 1.4, 0.03], flat("#3a3d40"), at: p + [0.75, 0.7, 0.1]))
                stage.addChild(box([0.36, 0.3, 0.12], flat("#2a2c2e"), at: p + [0.75, 1.35, 0.1]))
                let glow = ModelEntity(mesh: .generatePlane(width: 0.3, height: 0.24), materials: [UnlitMaterial(color: NSColor(calibratedRed: 1, green: 0.97, blue: 0.9, alpha: 1))])
                glow.position = p + [0.75, 1.35, 0.165]
                stage.addChild(glow)
            }
        }

        // The server room (the ground floor's): dark stone, its racks at the back wall with live
        // lights, a glass front.
        let doorX = Float(plan.serverDoor.minX) * k...Float(plan.serverDoor.maxX) * k
        if plan.hasServerRoom {
            let s = plan.server
            let (sc, sw, sd) = rect3(s)
            floorPlane(s, "server")
            stage.addChild(box([sw + t, fullH, t], slateWall, at: [sc.x, fullH / 2, sc.z - sd / 2 - t / 2]))
            for x in [sc.x - sw / 2 - t / 2, sc.x + sw / 2 + t / 2] { wallZ(sc.z - sd / 2, sc.z + sd / 2, x: x, h: fullH, slateWall) }
            let tallest = plan.racks.map(\.rect.height).max() ?? 1
            for rack in plan.racks {
                let rw = Float(rack.rect.width) * k, rh = 1.45 * Float(rack.rect.height / tallest), rd: Float = 0.55
                let p = world(CGPoint(x: rack.rect.midX, y: rack.rect.maxY), y: 0) + [0, rh / 2, -rd / 2]
                let body = box([rw, rh, rd], flat("#22272e", roughness: 0.4), at: p)
                body.name = rack.kind == .core ? "core" : ""
                body.generateCollisionShapes(recursive: false)
                stage.addChild(body)
                let rows = max(3, Int(rh / 0.12))
                for i in 0..<rows {
                    let y = rh - 0.1 - Float(i) * (rh - 0.18) / Float(max(1, rows - 1))
                    for j in 0..<3 {
                        let colors: [NSColor] = [.systemGreen, .systemTeal, j == 2 && i % 3 == 0 ? .systemOrange : .systemGreen]
                        let led = ModelEntity(mesh: .generateBox(size: [0.03, 0.02, 0.005]), materials: [UnlitMaterial(color: colors[j])])
                        led.position = [p.x - rw / 2 + 0.06 + Float(j) * 0.05, y, p.z + rd / 2 + 0.003]
                        stage.addChild(led)
                    }
                    stage.addChild(box([max(0.05, rw - 0.26), 0.015, 0.005], flat("#3a4450"), at: [p.x + 0.07, y, p.z + rd / 2 + 0.003]))
                }
            }
            // Glass across the server room's front, open at its door.
            var glass = PhysicallyBasedMaterial()
            glass.baseColor = .init(tint: NSColor(calibratedRed: 0.62, green: 0.8, blue: 0.86, alpha: 1))
            glass.roughness = .init(floatLiteral: 0.05)
            glass.blending = .transparent(opacity: .init(floatLiteral: 0.22))
            let front = sc.z + sd / 2 - 0.02
            for (x0, x1) in [(sc.x - sw / 2, doorX.lowerBound), (doorX.upperBound, sc.x + sw / 2)] where x1 - x0 > 0.05 {
                let pane = ModelEntity(mesh: .generateBox(size: [x1 - x0, 1.1, 0.02]), materials: [glass])
                pane.position = [(x0 + x1) / 2, 0.55, front]
                pane.components.set(DynamicLightShadowComponent(castsShadow: false))
                stage.addChild(pane)
                stage.addChild(box([x1 - x0, 0.03, 0.04], flat("#647280", roughness: 0.3), at: [(x0 + x1) / 2, 1.1, front]))
            }
            roomLabel("Server room", s, wallHeight: fullH)
            if index == 0, let robot = await load("people/robot-idle.usdz") {
                let b = robot.visualBounds(relativeTo: nil)
                robot.scale = .init(repeating: b.extents.y > 0 ? 0.55 / b.extents.y : 1)
                robot.position = world(plan.dock)
                if let a = robot.availableAnimations.first { robot.playAnimation(a.repeat()) }
                robot.name = "robot"
                robot.generateCollisionShapes(recursive: true)
                stage.addChild(robot)
                live.robot = robot
            }
        }

        // The lobby: terrazzo, a low back wall with the world clocks, the kitchen and the lounge.
        let l = plan.lobby
        let (lc, lw, ld) = rect3(l)
        // Above the ground floor the stairs come up through it, and its back is the building's.
        if let hole = plan.stairs, index > 0 { floorPlane(l, "terrazzo", hole: hole) } else { floorPlane(l, "terrazzo") }
        let lobbyBack = lc.z - ld / 2 - t / 2
        if plan.hasServerRoom {
            wallX(lc.x - lw / 2, lc.x + lw / 2, z: lobbyBack, h: innerH, plaster, gaps: [doorX])
        } else {
            windowWall(l, panes: 3)
        }
        for side in [FloorPlan.Side.left, .right] {
            let x = side == .left ? lc.x - lw / 2 - t / 2 : lc.x + lw / 2 + t / 2
            let gap = plan.lobbyDoors[side].map { [Float($0.minY) * k...Float($0.maxY) * k] } ?? []
            wallZ(lc.z - ld / 2, lc.z + ld / 2, x: x, h: cap, walnut, gaps: gap)
        }
        wallX(lc.x - lw / 2, lc.x + lw / 2, z: lc.z + ld / 2 + t / 2, h: cap, walnut,
              gaps: plan.hasServerRoom ? [Float(plan.entrance.minX) * k...Float(plan.entrance.maxX) * k] : [])
        for (i, cr) in plan.clocks.enumerated() where index == 0 {  // the world clocks: the ground floor's lobby
            guard let clock = look.instance?.clocks[safe: i] else { continue }
            var cal = Calendar(identifier: .gregorian)
            cal.timeZone = TimeZone(identifier: clock.tz) ?? .current
            let now = Date()
            let time = String(format: "%02d:%02d", cal.component(.hour, from: now), cal.component(.minute, from: now))
            let sk = LabelArt.clock(city: clock.city, time: time, night: !day, colon: true, size: cr.size, studio: true)
            guard let cg = sk.cgImage() as CGImage?, let tex = try? await TextureResource(image: cg, options: .init(semantic: .color)) else { continue }
            var m = PhysicallyBasedMaterial()
            m.baseColor = .init(texture: .init(tex))
            m.blending = .transparent(opacity: .init(floatLiteral: 1))
            let plane = ModelEntity(mesh: .generatePlane(width: Float(cr.width) * k * 1.4, height: Float(cr.height) * k * 1.4), materials: [m])
            plane.position = [Float(cr.midX) * k, innerH - 0.3, lobbyBack + t / 2 + 0.004]
            stage.addChild(plane)
        }
        roomLabel("Lobby", l, wallHeight: plan.hasServerRoom ? innerH : fullH)
        let counter = plan.counter
        let segments = max(1, Int((Float(counter.width) * k / 0.6).rounded()))
        for i in 0..<segments {
            let x = counter.minX + (CGFloat(i) + 0.5) * counter.width / CGFloat(segments)
            _ = await place("kitchenBar", cache: &cache, in: stage, at: world(CGPoint(x: x, y: counter.midY)), width: Float(counter.width) * k / Float(segments))
        }
        _ = await place("kitchenCoffeeMachine", cache: &cache, in: stage, at: world(CGPoint(x: plan.espresso.midX, y: counter.midY), y: 0.9), width: 0.3)
        // Everything in the lobby stays inside its walls.
        let inLobby = l.insetBy(dx: 6, dy: 6)
        if let e = await place("kitchenFridge", cache: &cache, in: stage, at: world(CGPoint(x: plan.fridge.midX, y: plan.fridge.midY)), width: 0.6) { keep(e, inside: inLobby) }
        _ = await place("plantSmall2", cache: &cache, in: stage, at: world(CGPoint(x: plan.cooler.midX, y: plan.cooler.midY)), width: 0.3)
        // The lounge: the sofa with its coffee table in front, on a rug; the café tables either side
        // with a chair in front and behind (beside them the sofa and the walls are too close).
        let sofaAt = world(CGPoint(x: plan.sofa.midX, y: plan.sofa.midY - 6))
        if let e = await place("rugRounded", cache: &cache, in: stage, at: sofaAt + [0, 0, 0.42], width: 2.0) {
            tint(e, "#b9a48a")
            keep(e, inside: inLobby)
        }
        if let e = await place("loungeSofaLong", cache: &cache, in: stage, at: sofaAt, width: Float(plan.sofa.width) * k * 1.4) {
            tint(e, "#8a5638")
            keep(e, inside: inLobby)
            let front = e.visualBounds(relativeTo: nil).max.z
            if let t = await place("tableCoffee", cache: &cache, in: stage, at: [sofaAt.x, 0, front + 0.36]) { keep(t, inside: inLobby) }
        }
        for t in plan.cafeTables {
            let p = world(CGPoint(x: t.midX, y: t.midY))
            if let e = await place("tableRound", cache: &cache, in: stage, at: p, width: 0.6) {
                tint(e, "#a6774c")
                keep(e, inside: inLobby)
            }
            for a in [Float(0), .pi] {
                if let e = await place("chair", cache: &cache, in: stage, at: p + [sin(a) * 0.48, 0, cos(a) * 0.48], turn: a + .pi, width: 0.4) {
                    tint(e, "#6b4428")
                    keep(e, inside: inLobby)
                }
            }
        }
        for x in [plan.stairs.map { $0.maxX + 20 } ?? l.minX + 24, l.maxX - 24] {
            _ = await place("pottedPlant", cache: &cache, in: stage, at: world(CGPoint(x: x, y: l.maxY - 30)))
        }

        // Desks and people.
        let deskTop: Float = 0.74
        let height: Float = Float(Studio3DSpike.env["STORMO_3D_HEIGHT"] ?? "") ?? 0.8
        for ws in plan.workstations {
            let desk = CGRect(x: ws.rect.minX + 4, y: ws.rect.minY + 8, width: 148, height: 62)
            _ = await place("desk", cache: &cache, in: stage, at: world(CGPoint(x: desk.midX, y: desk.midY)))
            let agent = ws.agent.flatMap { id in fleet.agents.first { $0.id == id } }
            let apps = agent.map { look.desk(for: $0).apps.count } ?? 1
            for (i, m) in OfficeGeometry.monitors(ws, count: apps).enumerated() {
                let monitor = await place("computerScreen", cache: &cache, in: stage, at: world(CGPoint(x: m.rect.midX, y: desk.minY + 14), y: deskTop),
                                          turn: Float(i == 0 ? 1 : -1) * (apps > 1 ? 0.12 : 0), width: Float(m.rect.width) * k * 1.1)
                // Its face: what its person is doing (Studio3DMetal swaps the picture as they work).
                if let monitor, let agent {
                    let lb = monitor.visualBounds(relativeTo: monitor)
                    let face = ModelEntity(mesh: .generatePlane(width: lb.extents.x * Self.screenFace.width, height: lb.extents.y * Self.screenFace.height),
                                           materials: [UnlitMaterial(color: .white)])
                    face.orientation = simd_quatf(angle: -Self.screenFace.lean, axis: [1, 0, 0])
                    face.position = SIMD3<Float>(lb.center.x, lb.min.y + lb.extents.y * Self.screenFace.lift, lb.center.z)
                        + face.orientation.act([0, 0, Self.screenFace.standOff])
                    face.name = "screen:\(agent.id):\(i)"
                    monitor.addChild(face)
                    screenArt["\(agent.id):\(i)"] = (look.desk(for: agent).apps[i], look.hue(unit: agent.unit))
                }
            }
            _ = await place("computerKeyboard", cache: &cache, in: stage, at: world(CGPoint(x: desk.midX, y: desk.midY + 6), y: deskTop))
            _ = await place("lampRoundTable", cache: &cache, in: stage, at: world(CGPoint(x: desk.minX + 14, y: desk.minY + 14), y: deskTop))
            if let chair = await place("chairDesk", cache: &cache, in: stage, at: world(CGPoint(x: ws.seat.x, y: ws.seat.y + Self.seatBack + Self.chairBehindSeat)), turn: .pi) { tint(chair, "#3a3d40") }
            guard Studio3DSpike.env["STORMO_3D_NOPEOPLE"] == nil else { continue }
            guard let a = agent, let e = await person(a.id, sprite: look.sprite(for: a), clip: "sit", height: height) else { continue }
            e.position = world(CGPoint(x: ws.seat.x, y: ws.seat.y + Self.seatBack), y: Studio3DLive.chairSeat)
            e.orientation = simd_quatf(angle: .pi, axis: [0, 1, 0])
            stage.addChild(e)
            plates.append((a.name, e, height + 0.15))
            live.people[a.id] = (e, Self.model(for: look.sprite(for: a)))
        }
    }
}

private extension Array {
    subscript(safe i: Int) -> Element? { indices.contains(i) ? self[i] : nil }
}
