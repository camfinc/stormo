#if DEBUG
import AppKit
import Combine
import RealityKit
import StormoKit
import SwiftUI

/// Debug builds only: the Studio 3D spike (M1). With STORMO_OFFICE_3D=<assets dir> the Studio floor
/// is drawn by RealityKit instead of SpriteKit. Nothing here ships in Release, and its models are
/// read from that directory, not the app bundle.
///   STORMO_3D_STAGE   probe | character | room (default)
///   STORMO_3D_CROWD   extra walkers in the room, for cost numbers
///   STORMO_OFFICE_HOUR the sun's hour (as in Studio)
enum Studio3DSpike {
    static var env: [String: String] { ProcessInfo.processInfo.environment }
    static var assets: URL? {
        env["STORMO_OFFICE_3D"].flatMap { $0.isEmpty ? nil : URL(filePath: $0) }
    }
}

/// The spike's view in the Office: an ARView (RealityKit's AppKit view, which can snapshot itself).
struct Studio3DSpikeView: NSViewRepresentable {
    let fleet: Fleet
    let look: OfficeLook

    func makeNSView(context: Context) -> Studio3DARView {
        let v = Studio3DARView(frame: NSRect(x: 0, y: 0, width: 1200, height: 800))
        v.build(fleet: fleet, look: look)
        return v
    }

    func updateNSView(_ v: Studio3DARView, context: Context) {}
}

final class Studio3DARView: ARView {
    private var built = false
    private var updates: Cancellable?
    /// Name plates (AppKit labels) that follow an entity's head.
    private var plates: [(label: NSTextField, entity: Entity, lift: Float)] = []
    /// Frames drawn since the last report (the scene's update fires once per frame).
    private var frames = 0
    private var framesSince = Date()

    func build(fleet: Fleet, look: OfficeLook) {
        guard !built else { return }
        built = true
        environment.background = .color(NSColor(calibratedRed: 0.17, green: 0.14, blue: 0.12, alpha: 1))
        switch Studio3DSpike.env["STORMO_3D_STAGE"] ?? "room" {
        case "probe": probe()
        case "character": Task { await characterTest() }
        case "floor": Task { await floorProbe() }
        default: Task { await room(fleet: fleet, look: look) }
        }
        updates = scene.subscribe(to: SceneEvents.Update.self) { [weak self] _ in
            guard let self else { return }
            self.followPlates()
            self.frames += 1
            let t = Date().timeIntervalSince(self.framesSince)
            if t >= 5 {
                print("3d-fps: \(String(format: "%.1f", Double(self.frames) / t))")
                self.frames = 0
                self.framesSince = Date()
            }
        }
    }

    // MARK: Shared pieces

    func load(_ name: String) async -> Entity? {
        guard let dir = Studio3DSpike.assets else { return nil }
        do { return try await Entity(contentsOf: dir.appending(path: name)) } catch {
            print("3d-load: \(name) failed: \(error)")
            return nil
        }
    }

    /// A telephoto camera: far away with a narrow lens, so nearly orthographic. (ARView draws no
    /// shadows under an orthographic camera and picks with a perspective ray; this keeps both.)
    func addCamera(_ root: Entity, target: SIMD3<Float>, halfHeight: Float, pitch: SIMD3<Float> = [0, 6, 4]) {
        let camera = Entity()
        let distance: Float = 30
        camera.components.set(PerspectiveCameraComponent(near: 10, far: 200, fieldOfViewInDegrees: 2 * atan(halfHeight / distance) * 180 / .pi))
        camera.look(at: target, from: target + simd_normalize(pitch) * distance, relativeTo: nil)
        root.addChild(camera)
    }

    func addPlate(_ text: String, on entity: Entity, lift: Float) {
        guard Studio3DSpike.env["STORMO_3D_NOPLATES"] == nil else { return }
        let label = NSTextField(labelWithString: text)
        label.font = .systemFont(ofSize: 11, weight: .semibold)
        label.textColor = NSColor(calibratedRed: 0.16, green: 0.13, blue: 0.11, alpha: 1)
        label.backgroundColor = NSColor(calibratedRed: 0.98, green: 0.96, blue: 0.92, alpha: 0.95)
        label.drawsBackground = true
        label.wantsLayer = true
        label.layer?.cornerRadius = 5
        label.sizeToFit()
        label.frame.size.width += 10
        label.alignment = .center
        addSubview(label)
        plates.append((label, entity, lift))
    }

    private func followPlates() {
        for p in plates {
            guard let pt = project(p.entity.position(relativeTo: nil) + [0, p.lift, 0]) else { continue }
            p.label.frame.origin = CGPoint(x: pt.x - p.label.frame.width / 2, y: pt.y + 4)
        }
    }

    /// The agent under a view point: a click's answer.
    func agent(at point: CGPoint) -> String? {
        var e = entity(at: point)
        while let cur = e {
            if cur.name.hasPrefix("agent:") { return String(cur.name.dropFirst(6)) }
            e = cur.parent
        }
        return nil
    }

    override func mouseDown(with event: NSEvent) {
        let p = convert(event.locationInWindow, from: nil)
        print("3d-click: \(agent(at: p) ?? "nothing")")
        super.mouseDown(with: event)
    }

    /// The rendered frame, for DebugSnapshot.
    /// The name plates are AppKit views over the render, which a snapshot leaves out: draw them in.
    func capture(_ done: @escaping (NSImage?) -> Void) {
        let labels = plates.map { (text: $0.label.stringValue, frame: $0.label.frame, font: $0.label.font) }
        let size = bounds.size
        snapshot(saveToHDR: false) { image in
            guard let image else { return done(nil) }
            let out = NSImage(size: size)
            out.lockFocus()
            image.draw(in: NSRect(origin: .zero, size: size))
            for l in labels {
                NSColor(calibratedRed: 0.98, green: 0.96, blue: 0.92, alpha: 0.95).setFill()
                NSBezierPath(roundedRect: l.frame, xRadius: 5, yRadius: 5).fill()
                let attrs: [NSAttributedString.Key: Any] = [.font: l.font ?? .systemFont(ofSize: 11), .foregroundColor: NSColor(calibratedRed: 0.16, green: 0.13, blue: 0.11, alpha: 1)]
                let s = NSAttributedString(string: l.text, attributes: attrs)
                s.draw(at: NSPoint(x: l.frame.midX - s.size().width / 2, y: l.frame.midY - s.size().height / 2))
            }
            out.unlockFocus()
            done(out)
        }
    }

    // MARK: Step 1: the probe (camera, light, shadow, click, projection)

    private func probe() {
        let root = AnchorEntity(world: .zero)
        scene.addAnchor(root)
        root.addChild(ModelEntity(mesh: .generatePlane(width: 8, depth: 5), materials: [SimpleMaterial(color: .init(white: 0.85, alpha: 1), isMetallic: false)]))
        let box = ModelEntity(mesh: .generateBox(size: 0.8), materials: [SimpleMaterial(color: .systemOrange, isMetallic: false)])
        box.position = [0, 0.4, 0]
        box.name = "agent:probe-box"
        box.generateCollisionShapes(recursive: false)
        root.addChild(box)
        let sun = DirectionalLight()
        sun.light.intensity = 3000
        sun.shadow = DirectionalLightComponent.Shadow(maximumDistance: 45, depthBias: 1)
        sun.look(at: .zero, from: [-3, 5, 2], relativeTo: nil)
        root.addChild(sun)
        addCamera(root, target: .zero, halfHeight: 3.4)
        DispatchQueue.main.asyncAfter(deadline: .now() + 2) { [weak self] in
            guard let self, let p = self.project(box.position(relativeTo: nil)) else { return }
            print("3d-probe: project=\(Int(p.x)),\(Int(p.y)) click=\(self.agent(at: p) ?? "nil")")
        }
    }

    // MARK: The whole floor's width under the telephoto camera

    /// A floor-sized plane (16 × 10 m) with boxes at its corners: perspective and shadow sharpness
    /// at the scale of the whole office.
    private func floorProbe() async {
        let root = AnchorEntity(world: .zero)
        scene.addAnchor(root)
        root.addChild(ModelEntity(mesh: .generatePlane(width: 16, depth: 10), materials: [SimpleMaterial(color: .init(white: 0.85, alpha: 1), isMetallic: false)]))
        for x in [-7, 0, 7] as [Float] {
            for z in [-4, 4] as [Float] {
                let b = ModelEntity(mesh: .generateBox(size: 0.8), materials: [SimpleMaterial(color: .systemOrange, isMetallic: false)])
                b.position = [x, 0.4, z]
                root.addChild(b)
            }
        }
        let sun = DirectionalLight()
        sun.light.intensity = 3000
        let distance = Float(Studio3DSpike.env["STORMO_3D_DISTANCE"] ?? "") ?? 30
        sun.shadow = DirectionalLightComponent.Shadow(maximumDistance: distance + 15, depthBias: 1)
        sun.look(at: .zero, from: [-3, 5, 2], relativeTo: nil)
        root.addChild(sun)
        let camera = Entity()
        camera.components.set(PerspectiveCameraComponent(near: 5, far: 300, fieldOfViewInDegrees: 2 * atan(5.2 / distance) * 180 / .pi))
        camera.look(at: .zero, from: simd_normalize(SIMD3<Float>(0, 5, 4)) * distance, relativeTo: nil)
        root.addChild(camera)
    }

    // MARK: Step 2: one character, its clips, a clip from another file on the same skeleton

    private func characterTest() async {
        let root = AnchorEntity(world: .zero)
        scene.addAnchor(root)
        root.addChild(ModelEntity(mesh: .generatePlane(width: 8, depth: 5), materials: [SimpleMaterial(color: .init(white: 0.85, alpha: 1), isMetallic: false)]))
        let sun = DirectionalLight()
        sun.light.intensity = 3000
        sun.shadow = DirectionalLightComponent.Shadow(maximumDistance: 45, depthBias: 1)
        sun.look(at: .zero, from: [-3, 5, 2], relativeTo: nil)
        root.addChild(sun)
        addCamera(root, target: [0, 0.5, 0], halfHeight: 2.2)
        // Every converted clip on its own model, plus a walk borrowed from another file.
        let clips = ["walk", "sit", "idle", "holding-right", "interact-right"]
        var models: [Entity] = []
        for (i, clip) in clips.enumerated() {
            guard let e = await load("people/male-a-\(clip).usdz") else { continue }
            e.position = [Float(i) * 1.3 - 2.6, 0, 0]
            root.addChild(e)
            models.append(e)
            let anims = e.availableAnimations
            if let a = anims.first { e.playAnimation(a.repeat()) }
            print("3d-char: \(clip) animations=\(anims.count) playing=\(!anims.isEmpty)")
        }
        if let walker = models.first, let walk = walker.availableAnimations.first, let borrower = await load("people/male-a-idle.usdz") {
            borrower.position = [0, 0, 1.4]
            root.addChild(borrower)
            borrower.playAnimation(walk.repeat())
        }
    }
}
#endif
