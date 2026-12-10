import AppKit
import RealityKit
import StormoKit
import SwiftUI

/// The Studio 3D style: the floor built in 3D (RealityKit loads and assembles it) and drawn by our
/// own Metal renderer (Studio3DMetal). Its models are Kenney's CC0 kits in Office3D.bundle
/// (LICENSE.txt there); STORMO_OFFICE_3D=<dir> reads them from a directory instead. For working on it:
///   STORMO_3D_STAGE   probe | character | floor | room | building (default)
///   STORMO_3D_FPS     frames a second (default 30)
///   STORMO_3D_ENGINE  metal (default: Studio3DMetal) | reality (RealityKit draws, ~3× the CPU)
///   STORMO_3D_CROWD   extra walkers in the room, for cost numbers
///   STORMO_3D_NOSHADOW, _NOANIM, _NOPEOPLE, _NOFURNITURE, _NOPLATES  switch a part off (cost numbers)
///   STORMO_3D_SCALE   pixels drawn per point (default: the screen's)
///   STORMO_OFFICE_HOUR the sun's hour (as in Studio)
enum Studio3DSpike {
    static var env: [String: String] { ProcessInfo.processInfo.environment }
    /// STORMO_3D_CLIP: every person plays this clip (to look at skinning).
    static let forcedClip = ProcessInfo.processInfo.environment["STORMO_3D_CLIP"]
    /// Drawn by our own Metal renderer (Studio3DMetal) unless STORMO_3D_ENGINE=reality.
    static let metal = ProcessInfo.processInfo.environment["STORMO_3D_ENGINE"] != "reality"
    /// The office's storeys for this fleet (stormo.yaml office.floors; STORMO_OFFICE_FLOORS="a,b;c"
    /// stands in for it in debug builds), ground floor first.
    static func floors(look: OfficeLook, fleet: Fleet) -> [[String]] {
        var configured: [[String]]?
        #if DEBUG
        configured = ProcessInfo.processInfo.environment["STORMO_OFFICE_FLOORS"].map { $0.split(separator: ";").map { $0.split(separator: ",").map(String.init) } }
        #endif
        return look.floors(units: fleet.units.map(\.id), configured: configured)
    }

    /// The storey the Office last showed (STORMO_3D_FLOOR in debug builds).
    static var savedFloor: Int {
        #if DEBUG
        if let f = Int(ProcessInfo.processInfo.environment["STORMO_3D_FLOOR"] ?? "") { return f }
        #endif
        return AppModel.defaults.integer(forKey: "office.studio3d.floor")
    }

    /// What is built: the office (building), or a debug stage (STORMO_3D_STAGE).
    static let stage = ProcessInfo.processInfo.environment["STORMO_3D_STAGE"] ?? "building"

    /// Debug snapshots draw even when their window is covered.
    static let snapshotting = ProcessInfo.processInfo.environment["STORMO_SNAPSHOT"] != nil
    /// The hour the floor is lit for (STORMO_OFFICE_HOUR pins it) and whether that is day.
    static let hourOverride = Int(ProcessInfo.processInfo.environment["STORMO_OFFICE_HOUR"] ?? "")
    static func hour() -> Int { hourOverride ?? Calendar.current.component(.hour, from: Date()) }
    static func isDay() -> Bool { (7..<19).contains(hour()) }

    /// Where the models are: the app's Office3D.bundle, or STORMO_OFFICE_3D.
    static let assets: URL? = {
        if let dir = ProcessInfo.processInfo.environment["STORMO_OFFICE_3D"], !dir.isEmpty { return URL(filePath: dir) }
        return Bundle.main.url(forResource: "Office3D", withExtension: "bundle")
    }()
}

/// The spike's view in the Office.
struct Studio3DSpikeView: NSViewRepresentable {
    let fleet: Fleet
    let look: OfficeLook
    var clockOffset: Int64 = 0
    var angle: Studio3DAngle = .isometric
    /// The storey shown (all of them at Exploded Floors).
    var floor = 0
    var frames: [String: NSImage] = [:]
    var selection: OfficeSelection?
    var controller: Studio3DController?
    var onSelect: (OfficeSelection?) -> Void = { _ in }
    var onOpen: (String) -> Void = { _ in }
    var menuForAgent: (String) -> NSMenu? = { _ in nil }

    /// What the built scene depends on: a change rebuilds it (the instance's look can arrive after
    /// the first frame, as OfficeScene's rosterKey handles).
    private var key: String {
        let units = look.instance.map { i in i.units.keys.sorted().map { "\($0)=\(i.units[$0]!)" }.joined(separator: ",") } ?? "-"
        let floors = Studio3DSpike.floors(look: look, fleet: fleet).map { $0.joined(separator: ",") }.joined(separator: ";")
        // Each picture by its image, not only its place: a picture replaced in the same place is hung again.
        let pictures = frames.sorted { $0.key < $1.key }.map { "\($0.key)#\(ObjectIdentifier($0.value).hashValue)" }.joined(separator: ",")
        return fleet.agents.map { "\($0.id):\($0.unit)" }.joined(separator: ",") + "|" + units + "|" + floors + "|" + pictures
    }

    func makeNSView(context: Context) -> Studio3DRenderView {
        Studio3DRenderView(frame: NSRect(x: 0, y: 0, width: 1200, height: 800))
    }

    func updateNSView(_ v: Studio3DRenderView, context: Context) {
        v.latestFleet = fleet
        v.clockOffset = clockOffset
        v.frameImages = frames
        controller?.view = v
        v.onSelect = onSelect
        v.onOpen = onOpen
        v.menuForAgent = menuForAgent
        if v.selection != selection { v.selection = selection }
        if v.angle != angle {
            let exploded = v.angle == .exploded || angle == .exploded
            v.angle = angle
            v.applyFloors(reframe: exploded)
            if !exploded { v.home() }
        }
        if v.floor != floor {
            v.floor = floor
            v.applyFloors(reframe: false)
        }
        let key = self.key
        guard v.builtKey != key else { return }
        v.builtKey = key
        let fleet = self.fleet, look = self.look
        v.whenInWindow { [weak v] in
            guard let v else { return }
            v.reset()
            switch Studio3DSpike.stage {
            case "probe": await v.probe()
            case "character": await v.characterTest()
            case "floor": await v.floorProbe()
            case "room": await v.room(fleet: fleet, look: look)
            default: await v.building(fleet: fleet, look: look)
            }
        }
    }
}

extension Studio3DRenderView {
    func load(_ name: String) async -> Entity? {
        guard let dir = Studio3DSpike.assets else { return nil }
        do { return try await Entity(contentsOf: dir.appending(path: name)) } catch {
            print("3d-load: \(name) failed: \(error)")
            return nil
        }
    }

    private func plane(_ w: Float, _ d: Float) -> ModelEntity {
        ModelEntity(mesh: .generatePlane(width: w, depth: d), materials: [SimpleMaterial(color: .init(white: 0.85, alpha: 1), isMetallic: false)])
    }

    private func sun(at target: SIMD3<Float> = .zero, range: Float = 45) -> DirectionalLight {
        let sun = DirectionalLight()
        sun.light.intensity = 3000
        sun.shadow = DirectionalLightComponent.Shadow(maximumDistance: range, depthBias: 1)
        sun.look(at: target, from: target + [-3, 5, 2], relativeTo: nil)
        return sun
    }

    /// Camera, light, shadow, click, projection on two cubes.
    func probe() async {
        root.addChild(plane(8, 5))
        let box = ModelEntity(mesh: .generateBox(size: 0.8), materials: [SimpleMaterial(color: .systemOrange, isMetallic: false)])
        box.position = [0, 0.4, 0]
        box.name = "agent:probe-box"
        box.generateCollisionShapes(recursive: false)
        root.addChild(box)
        root.addChild(sun())
        sky(day: true)
        if Studio3DSpike.env["STORMO_3D_ORTHO"] != nil { aimOrthographic(at: .zero, height: 6) } else { aimTelephoto(at: .zero, halfHeight: 3) }
        try? await Task.sleep(for: .seconds(2))
        if let p = project(box.position(relativeTo: nil)) {
            print("3d-probe: project=\(Int(p.x)),\(Int(p.y)) click=\(agent(at: p) ?? "nil")")
        }
    }

    /// A floor-sized plane (16 × 10 m) with boxes at its corners: perspective and shadow at the
    /// whole office's scale.
    func floorProbe() async {
        root.addChild(plane(16, 10))
        for x in [-7, 0, 7] as [Float] {
            for z in [-4, 4] as [Float] {
                let b = ModelEntity(mesh: .generateBox(size: 0.8), materials: [SimpleMaterial(color: .systemOrange, isMetallic: false)])
                b.position = [x, 0.4, z]
                root.addChild(b)
            }
        }
        let distance = Float(Studio3DSpike.env["STORMO_3D_DISTANCE"] ?? "") ?? 30
        root.addChild(sun(range: distance + 20))
        sky(day: true)
        aimTelephoto(at: .zero, halfHeight: 5.2, distance: distance)
    }

    /// Every converted clip on its own model, plus a walk borrowed from another file.
    func characterTest() async {
        root.addChild(plane(9, 5))
        root.addChild(sun())
        sky(day: true)
        aimTelephoto(at: [0, 0.4, 0], halfHeight: 2)
        let clips = ["walk", "sit", "idle", "holding-right", "interact-right"]
        for (i, clip) in clips.enumerated() {
            guard let e = await load("people/male-a-\(clip).usdz") else { continue }
            e.position = [Float(i) * 1.5 - 3, 0, 0]
            root.addChild(e)
            let anims = e.availableAnimations
            if let a = anims.first { e.playAnimation(a.repeat()) }
            print("3d-char: \(clip) animations=\(anims.count)")
        }
    }
}
