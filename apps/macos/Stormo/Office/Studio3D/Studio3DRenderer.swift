import AppKit
import Metal
import MetalKit
import RealityKit
import StormoKit

/// The Studio 3D floor's view: a Metal view drawn by our renderer (Studio3DMetal) on our own clock
/// (STORMO_3D_FPS, default 30) and only when something changed; with STORMO_3D_ENGINE=reality by
/// RealityKit's offscreen RealityRenderer instead (created only then). The camera is ours
/// (Studio3DCamera.swift), so projection, picking and snapshots are exact.
final class Studio3DRenderView: NSView, MTKViewDelegate {
    /// RealityKit's renderer: only made when it draws (its threads and memory are not free).
    private(set) lazy var renderer: RealityRenderer = {
        let r = try! RealityRenderer()
        r.entities.append(root)
        r.activeCamera = camera
        r.cameraSettings.colorBackground = .color(CGColor(srgbRed: 0.17, green: 0.14, blue: 0.12, alpha: 1))
        return r
    }()
    let root = Entity()
    let camera = Entity()
    private let metal: MTKView
    private let device: MTLDevice
    private let queue: MTLCommandQueue
    private var target: MTLTexture?
    private var timer: Timer?
    private var last = CACurrentMediaTime()
    private var frames = 0
    private var framesSince = CACurrentMediaTime()
    /// Called each frame before rendering (walkers and the like).
    var onFrame: ((TimeInterval) -> Void)?
    /// Orthographic: the view's height in world metres. Perspective when nil.
    private(set) var orthoHeight: Float?
    var fovDegrees: Float = 50
    /// Name plates (AppKit labels) that follow an entity's head.
    private(set) var plates: [(label: NSTextField, entity: Entity, lift: Float)] = []
    /// The data the scene was built from (Studio3DSpikeView rebuilds when it changes).
    var builtKey: String?
    /// The latest fleet and the server's clock offset, for live playback each frame.
    var latestFleet: Fleet?
    var clockOffset: Int64 = 0
    var live: Studio3DLive?
    /// Our own renderer, when it draws instead of RealityKit (Studio3DSpike.metal).
    private(set) var engine: Studio3DMetal?
    /// The look the floor was last built with, and whether it was built by day (the sun, the
    /// lamps): when the hour crosses dawn or dusk it is built again.
    var latestLook: OfficeLook?
    /// The rooms' pictures by "unit/n" (AppModel.frames), hung when the floor is built.
    var frameImages: [String: NSImage] = [:]
    var builtDay: Bool?
    /// Each monitor's face ("<agent>:<n>"): the app it shows and its person's unit colour.
    var screenArt: [String: (app: String, hue: String)] = [:]
    private var nextDayCheck = CACurrentMediaTime() + 30

    // Selection, set from the Office (OfficeView) and reported back to it.
    var onSelect: ((OfficeSelection?) -> Void)?
    var onOpen: ((String) -> Void)?
    var menuForAgent: ((String) -> NSMenu?)?
    var selection: OfficeSelection? {
        didSet { if oldValue != selection { stylePlates() } }
    }

    // Storeys: which is shown, each one's bounds, each person's.
    var floor = 0
    var floorBounds: [(min: SIMD3<Float>, max: SIMD3<Float>)] = []
    var agentFloor: [String: Int] = [:]
    /// The storey shown in full (nil: a building of one); the others are drawn greyed.
    var activeFloor: Int? { floorBounds.count < 2 ? nil : min(max(floor, 0), floorBounds.count - 1) }
    func isActive(_ storey: Int) -> Bool { activeFloor.map { $0 == storey } ?? true }
    /// The storeys the camera frames: the active one, all of them at Exploded Floors.
    var visibleFloors: Set<Int>? { angle == .exploded ? nil : activeFloor.map { [$0] } }

    /// Shows the active storey in full and the others greyed (labels only on the active one) and
    /// frames them: a new floor keeps the view and glides up or down to it while the old storey
    /// fades into the new one; `reframe` fits anew.
    func applyFloors(reframe: Bool) {
        guard !floorBounds.isEmpty else { return }
        let visible = visibleFloors
        let before = engine?.activeFloor
        let switches = engine != nil && before != nil && before != activeFloor && cam.placed && !reframe
        engine?.activeFloor = activeFloor
        engine?.ghostAbove = angle != .top
        showPlates(fading: switches)
        let shown = visible.map { $0.map { floorBounds[$0] } } ?? floorBounds
        let b = (min: shown.map(\.min).reduce(SIMD3<Float>(repeating: .infinity)) { simd_min($0, $1) },
                 max: shown.map(\.max).reduce(SIMD3<Float>(repeating: -.infinity)) { simd_max($0, $1) })
        let ground = visible?.first.map { Float($0) * Self.storey } ?? 0
        let rise = ground - groundY
        if switches {
            // A switch already under way glides on from where it is.
            let reduce = NSWorkspace.shared.accessibilityDisplayShouldReduceMotion
            if !reduce {
                floorSwitch = FloorSwitch(rise: rise + (floorSwitch.map { $0.rise - $0.risen } ?? 0))
            } else {
                cam.target.y += rise
                floorSwitch = FloorSwitch(rise: 0, duration: 0.2)
            }
            engine?.switching = (before, 0)
            if window != nil { startClock(fast: true) }
        } else {
            if cam.placed, !reframe { cam.target.y += rise }
            finishSwitch()
        }
        if reframe { cam.placed = false }
        frameScene(b, ground: ground)
        needsFrame = true
    }

    /// A storey switch under way: the camera rises (or falls) `rise` metres over `duration`, the
    /// old storey fading out over the new one. Its clock starts at the first frame it draws.
    struct FloorSwitch {
        var rise: Float
        var risen: Float = 0
        var duration: TimeInterval = 0.5
        var start: TimeInterval?
    }
    private var floorSwitch: FloorSwitch?

    /// Ends a storey switch where it was headed: the camera at the new storey, the fade done, the
    /// clock back to its beat. Anything that places the camera anew (Fit, a new angle) ends it
    /// first, or the rest of the glide would carry the camera past where it was put.
    func finishSwitch() {
        guard let f = floorSwitch else { return }
        cam.target.y += f.rise - f.risen
        floorSwitch = nil
        engine?.switching = nil
        if window != nil { startClock() }
        needsFrame = true
    }

    /// Moves a storey switch on: the camera's share of the rise, the fade. False when none is under way.
    private func stepSwitch(_ now: TimeInterval) -> Bool {
        guard var f = floorSwitch else { return false }
        let start = f.start ?? now
        f.start = start
        let t = Float(min(1, (now - start) / f.duration))
        let eased = t < 0.5 ? 4 * t * t * t : 1 - pow(-2 * t + 2, 3) / 2
        let to = f.rise * eased
        cam.target.y += to - f.risen
        f.risen = to
        applyCamera()
        engine?.switching?.progress = eased
        if t >= 1 {
            floorSwitch = nil
            engine?.switching = nil
            if window != nil { startClock() }
        } else {
            floorSwitch = f
        }
        return true
    }

    /// Name plates show on the active storey only; on a switch they fade across.
    private func showPlates(fading: Bool) {
        for p in plates {
            let show = isActive(Self.floorIndex(of: p.entity))
            guard fading, show == p.label.isHidden else {
                p.label.isHidden = !show
                p.label.alphaValue = 1
                continue
            }
            let label = p.label
            if show {
                label.alphaValue = 0
                label.isHidden = false
            }
            NSAnimationContext.runAnimationGroup { c in
                c.duration = 0.35
                label.animator().alphaValue = show ? 1 : 0
            } completionHandler: { [weak self] in
                MainActor.assumeIsolated {
                    guard let self, let p = self.plates.first(where: { $0.label === label }) else { return }
                    label.isHidden = !self.isActive(Self.floorIndex(of: p.entity))
                    label.alphaValue = 1
                }
            }
        }
    }

    /// The storey an entity stands on (its ancestor named floor:<n>), 0 when none.
    static func floorIndex(of e: Entity) -> Int {
        var cur: Entity? = e
        while let c = cur {
            if c.name.hasPrefix("floor:"), let n = Int(c.name.dropFirst(6)) { return n }
            cur = c.parent
        }
        return 0
    }

    // The camera (Studio3DCamera.swift).
    var cam = Studio3DCamera()
    var angle: Studio3DAngle = .saved
    /// What the camera frames: the built floor's bounds (nil before the first build).
    var sceneBounds: (min: SIMD3<Float>, max: SIMD3<Float>)?
    var fitHalfHeight: Float = 5
    var groundY: Float = 0
    var pressOnFloor = false
    var dragging = false
    var lastDrag: CGPoint = .zero

    /// Hands the built scene to the Metal renderer: from here RealityKit only holds it.
    func startMetal(day: Bool) {
        guard let live, let e = Studio3DMetal(device: device) else { return }
        e.load(root: root, day: day, people: live.people, robot: live.robot, clips: live.clips)
        for (key, art) in screenArt { e.setScreen(key, images: Self.screenImages(app: art.app, hue: art.hue)) }
        engine = e
        needsFrame = true
        #if DEBUG
        if Studio3DSpike.env["STORMO_3D_EVENTTEST"] != nil {
            Task { @MainActor [weak self] in
                try? await Task.sleep(for: .seconds(4))
                self?.eventTest()
            }
        }
        #endif
        if Studio3DSpike.env["STORMO_3D_PICKTEST"] != nil {
            Task { @MainActor [weak self] in
                try? await Task.sleep(for: .seconds(4))
                guard let self, let live = self.live else { return }
                for (id, p) in live.people.sorted(by: { $0.key < $1.key }) where p.entity.isEnabled {
                    let at = self.project(p.entity.position(relativeTo: nil) + [0, 0.5, 0])
                    print("3d-pick: \(id) -> \(at.map { self.agent(at: $0) ?? "nothing" } ?? "offscreen")")
                }
                // The click itself, on the first person: the Office's inspector should follow.
                if let (_, p) = live.people.sorted(by: { $0.key < $1.key }).first(where: { $0.value.entity.isEnabled }),
                   let at = self.project(p.entity.position(relativeTo: nil) + [0, 0.5, 0]) {
                    self.selection = self.thing(at: at)
                    self.onSelect?(self.selection)
                    print("3d-pick: clicked \(String(describing: self.selection))")
                }
            }
        }
    }

    private var generation = 0
    /// Starts a build: a later one makes this one stale.
    func beginBuild() -> Int {
        generation += 1
        return generation
    }
    func isCurrent(_ g: Int) -> Bool { g == generation }

    /// Empties the scene for a rebuild (the camera stays).
    func reset() {
        screenArt = [:]
        for child in Array(root.children) where child !== camera { child.removeFromParent() }
        for p in plates { p.label.removeFromSuperview() }
        plates = []
        onFrame = nil
        live = nil
        engine = nil
    }

    override init(frame: NSRect) {
        device = MTLCreateSystemDefaultDevice()!
        queue = device.makeCommandQueue()!
        metal = MTKView(frame: frame, device: device)
        super.init(frame: frame)
        metal.colorPixelFormat = .bgra8Unorm_srgb
        metal.framebufferOnly = false
        metal.isPaused = true
        metal.enableSetNeedsDisplay = false
        metal.delegate = self
        metal.autoresizingMask = [.width, .height]
        if let scale = Double(Studio3DSpike.env["STORMO_3D_SCALE"] ?? "") { renderScale = scale }
        addSubview(metal)
        root.addChild(camera)
        if !Studio3DSpike.metal { _ = renderer }
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }

    override var acceptsFirstResponder: Bool { true }
    /// A click acts even while the window is not key (no click spent only on bringing it forward).
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }

    /// Every event over the floor is the floor's: the Metal view and the name labels above it
    /// would otherwise take presses (a label would swallow a click or the start of a drag).
    override func hitTest(_ point: NSPoint) -> NSView? {
        super.hitTest(point) == nil ? nil : self
    }

    /// The person whose name label is under a view point (a click on a label is a click on them).
    func plateAgent(at point: CGPoint) -> String? {
        for p in plates where !p.label.isHidden && p.label.frame.contains(point) && p.entity.name.hasPrefix("agent:") {
            return String(p.entity.name.dropFirst(6))
        }
        return nil
    }

    /// A new size keeps the zoom the user chose; at the fit it fits again.
    override func setFrameSize(_ newSize: NSSize) {
        let changed = newSize != frame.size
        let wasFit = !isZoomed
        super.setFrameSize(newSize)
        if changed, cam.placed, sceneBounds != nil { refit(keepView: !wasFit) }
    }

    /// A build waiting for the view to reach a window (SwiftUI can make a view it never shows).
    private var pendingBuild: (@MainActor () async -> Void)?

    /// Runs `build` now if the view is in a window, else when it gets there (the latest wins).
    func whenInWindow(_ build: @escaping @MainActor () async -> Void) {
        if window != nil {
            Task { @MainActor in await build() }
        } else {
            pendingBuild = build
        }
    }

    /// The clock runs while the view is in a window (and comes back with it).
    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        timer?.invalidate()
        timer = nil
        guard window != nil else { return }
        if let build = pendingBuild {
            pendingBuild = nil
            Task { @MainActor in await build() }
        }
        startClock()
        needsFrame = true
    }

    /// The clock at its usual beat (STORMO_3D_FPS, default 30), or at 60 while a storey switch
    /// glides.
    private func startClock(fast: Bool = false) {
        timer?.invalidate()
        let fps = fast ? 60 : Double(Studio3DSpike.env["STORMO_3D_FPS"] ?? "") ?? 30
        timer = Timer.scheduledTimer(withTimeInterval: 1 / max(1, fps), repeats: true) { [weak self] _ in
            MainActor.assumeIsolated { self?.tick() }
        }
        timer?.tolerance = 0
    }

    // MARK: Camera and light

    /// A telephoto camera: perspective (RealityKit draws no shadows under an orthographic camera)
    /// but far away with a narrow lens, so it reads as orthographic. `halfHeight` metres of the
    /// target's plane fill half the view's height.
    func aimTelephoto(at target: SIMD3<Float>, halfHeight: Float, pitch: SIMD3<Float> = [0, 5, 4], distance: Float = 30) {
        orthoHeight = nil
        fovDegrees = 2 * atan(halfHeight / distance) * 180 / .pi
        camera.components.set(PerspectiveCameraComponent(near: 5, far: 300, fieldOfViewInDegrees: fovDegrees))
        camera.look(at: target, from: target + simd_normalize(pitch) * distance, relativeTo: nil)
    }

    /// A true orthographic camera (no shadows; kept for comparisons).
    func aimOrthographic(at target: SIMD3<Float>, height: Float, pitch: SIMD3<Float> = [0, 5, 4]) {
        orthoHeight = height
        var o = OrthographicCameraComponent()
        o.scale = height
        o.near = 0.1
        o.far = 300
        camera.components.set(o)
        camera.look(at: target, from: target + simd_normalize(pitch) * 30, relativeTo: nil)
    }

    /// The sky's light: a soft gradient (warm by day, blue at night) so shade is never black.
    func sky(day: Bool) {
        guard !Studio3DSpike.metal else { return }  // our renderer lights from its own sky
        let w = 256, h = 128
        guard let ctx = CGContext(data: nil, width: w, height: h, bitsPerComponent: 8, bytesPerRow: 0,
                                  space: CGColorSpace(name: CGColorSpace.sRGB)!, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { return }
        let top: [CGFloat] = day ? [1.0, 0.97, 0.9] : [0.30, 0.34, 0.52]
        let horizon: [CGFloat] = day ? [0.98, 0.88, 0.74] : [0.22, 0.22, 0.32]
        let ground: [CGFloat] = day ? [0.55, 0.42, 0.30] : [0.12, 0.10, 0.10]
        let colors = [top, horizon, ground].map { CGColor(srgbRed: $0[0], green: $0[1], blue: $0[2], alpha: 1) } as CFArray
        let g = CGGradient(colorsSpace: CGColorSpace(name: CGColorSpace.sRGB), colors: colors, locations: [0, 0.5, 1])!
        ctx.drawLinearGradient(g, start: CGPoint(x: 0, y: h), end: CGPoint(x: 0, y: 0), options: [])
        guard let image = ctx.makeImage(), let env = try? EnvironmentResource(equirectangular: image) else { return }
        renderer.lighting.resource = env
        renderer.lighting.intensityExponent = day ? 0.7 : -0.4
    }

    // MARK: Frames

    /// Pixels drawn per point: the screen's scale by default; less draws fewer and lets the layer
    /// scale the frame up.
    private var renderScale: Double?

    func mtkView(_ view: MTKView, drawableSizeWillChange size: CGSize) {
        target = nil
        needsFrame = true
    }

    /// Set when the next tick must draw whatever moved (a resize, a new scene, back in view).
    var needsFrame = true
    private var lastTick = CACurrentMediaTime()

    /// The clock's beat. RealityKit draws every beat; our renderer only when something on the floor
    /// changed (someone moved, or a pose's frame turned) and the window can be seen.
    private func tick() {
        guard let engine else {
            // RealityKit draws only when it is the engine (or a debug stage asks for it); while
            // our renderer is (re)loading nothing is drawn, and RealityKit is never created.
            if !Studio3DSpike.metal || Studio3DSpike.stage != "building" { metal.draw() }
            return
        }
        if let w = window, !w.occlusionState.contains(.visible), !Studio3DSpike.snapshotting {
            needsFrame = true
            return
        }
        let now = CACurrentMediaTime()
        if now > nextDayCheck {
            nextDayCheck = now + 30
            if let built = builtDay, built != Studio3DSpike.isDay(), let fleet = latestFleet, let look = latestLook {
                // Dawn or dusk: build again in the new light (the camera stays where it is).
                builtDay = nil
                Task { @MainActor in
                    reset()
                    await building(fleet: fleet, look: look)
                }
                return
            }
        }
        onFrame?(now - lastTick)
        lastTick = now
        if stepSwitch(now) { needsFrame = true }
        if let live, let fleet = latestFleet {
            // Who is in, per floor (as the timeline shows them): the rooms' lights follow.
            var present: [Int: Set<String>] = [:]
            for a in fleet.agents where live.people[a.id]?.entity.isEnabled == true {
                present[agentFloor[a.id] ?? 0, default: []].insert(a.unit)
            }
            if engine.light(present: present) { needsFrame = true }
            // The monitors follow their people (working, at the desk, away), as on the 2D floor.
            var looks: [String: Studio3DMetal.ScreenLook] = [:]
            for a in fleet.agents {
                looks[a.id] = switch OfficeLook.mode(of: a) {
                case .busy: .work
                case .alert: .alert
                case .idle, .arriving: .idle
                case .away, .unknown, .down: .off
                }
            }
            if looks != engine.screenLooks {
                engine.screenLooks = looks
                needsFrame = true
            }
        }
        if engine.changed(clipState: live?.clipState ?? [:], now: now) || needsFrame {
            needsFrame = false
            metal.draw()
        }
    }

    func draw(in view: MTKView) {
        let now = CACurrentMediaTime()
        let dt = min(0.25, now - last)
        last = now
        if engine == nil { onFrame?(dt) }
        followPlates()
        if let renderScale {
            view.autoResizeDrawable = false
            let want = CGSize(width: (view.bounds.width * renderScale).rounded(), height: (view.bounds.height * renderScale).rounded())
            if view.drawableSize != want { view.drawableSize = want }
        }
        guard let drawable = view.currentDrawable else {
            needsFrame = true
            return
        }
        let size = (drawable.texture.width, drawable.texture.height)
        if target == nil || target!.width != size.0 || target!.height != size.1 {
            let d = MTLTextureDescriptor.texture2DDescriptor(pixelFormat: .bgra8Unorm_srgb, width: size.0, height: size.1, mipmapped: false)
            d.usage = [.renderTarget, .shaderRead]
            d.storageMode = .shared
            target = device.makeTexture(descriptor: d)
        }
        guard let target else {
            needsFrame = true
            return
        }
        if let engine {
            guard let cb = queue.makeCommandBuffer() else {
                needsFrame = true
                return
            }
            engine.encode(into: target, cb: cb, camera: camera, fovDegrees: fovDegrees, clipState: live?.clipState ?? [:], now: now)
            if let blit = cb.makeBlitCommandEncoder() {
                blit.copy(from: target, to: drawable.texture)
                blit.endEncoding()
            }
            cb.present(drawable)
            cb.commit()
            countFrame(now)
            return
        }
        guard !Studio3DSpike.metal || Studio3DSpike.stage != "building" else { return }
        guard let output = try? RealityRenderer.CameraOutput(.singleProjection(colorTexture: target)) else { return }
        let queue = self.queue
        try? renderer.updateAndRender(deltaTime: dt, cameraOutput: output, onComplete: { _ in
            guard let cb = queue.makeCommandBuffer(), let blit = cb.makeBlitCommandEncoder() else { return }
            blit.copy(from: target, to: drawable.texture)
            blit.endEncoding()
            cb.present(drawable)
            cb.commit()
        })
        countFrame(now)
    }

    private func countFrame(_ now: TimeInterval) {
        frames += 1
        if now - framesSince >= 5 {
            print("3d-fps: \(String(format: "%.1f", Double(frames) / (now - framesSince)))")
            frames = 0
            framesSince = now
        }
    }

    // MARK: Projection, picking, plates

    private var basis: (pos: SIMD3<Float>, fwd: SIMD3<Float>, right: SIMD3<Float>, up: SIMD3<Float>) {
        let m = camera.transformMatrix(relativeTo: nil)
        let pos = SIMD3<Float>(m.columns.3.x, m.columns.3.y, m.columns.3.z)
        let fwd = -simd_normalize(SIMD3<Float>(m.columns.2.x, m.columns.2.y, m.columns.2.z))
        let right = simd_normalize(SIMD3<Float>(m.columns.0.x, m.columns.0.y, m.columns.0.z))
        let up = simd_normalize(SIMD3<Float>(m.columns.1.x, m.columns.1.y, m.columns.1.z))
        return (pos, fwd, right, up)
    }

    /// A world point in view coordinates (AppKit's: origin bottom-left).
    func project(_ p: SIMD3<Float>) -> CGPoint? {
        let b = basis, d = p - b.pos
        let z = simd_dot(d, b.fwd)
        guard z > 0 else { return nil }
        let w = Float(bounds.width), h = Float(bounds.height)
        let halfH: Float = orthoHeight.map { $0 / 2 } ?? z * tan(fovDegrees * .pi / 360)
        let halfW = halfH * w / max(1, h)
        let x = simd_dot(d, b.right) / halfW, y = simd_dot(d, b.up) / halfH
        return CGPoint(x: CGFloat((x + 1) / 2 * w), y: CGFloat((y + 1) / 2 * h))
    }

    /// The ray through a view point (AppKit coordinates).
    func ray(through point: CGPoint) -> (origin: SIMD3<Float>, direction: SIMD3<Float>) {
        let b = basis
        let w = Float(bounds.width), h = Float(bounds.height)
        let nx = Float(point.x) / max(1, w) * 2 - 1, ny = Float(point.y) / max(1, h) * 2 - 1
        if let oh = orthoHeight {
            let halfH = oh / 2, halfW = halfH * w / max(1, h)
            return (b.pos + b.right * nx * halfW + b.up * ny * halfH, b.fwd)
        }
        let t = tan(fovDegrees * .pi / 360)
        return (b.pos, simd_normalize(b.fwd + b.right * nx * t * w / max(1, h) + b.up * ny * t))
    }

    /// What is under a view point: a person, the robot or the core rack (by our own ray, since
    /// RealityKit's collision world does not move with them when our renderer draws).
    func thing(at point: CGPoint) -> OfficeSelection? {
        if let id = plateAgent(at: point) ?? agent(at: point) { return .agent(id) }
        guard let live else { return nil }
        let r = ray(through: point)
        func near(_ e: Entity?, radius: Float, height: Float) -> Bool {
            guard let e, e.isEnabled else { return false }
            let base = e.position(relativeTo: nil)
            for h in stride(from: Float(0.05), through: height, by: 0.05) {
                let c = base + [0, h, 0]
                let t = simd_dot(c - r.origin, r.direction)
                let q = r.origin + r.direction * t
                if t > 0, simd_length(SIMD2(q.x - c.x, q.z - c.z)) < radius, abs(q.y - c.y) < 0.04 { return true }
            }
            return false
        }
        guard isActive(0) else { return nil }  // the robot and the racks: ground floor
        if near(live.robot, radius: 0.35, height: 0.6) { return .robot }
        if near(root.findEntity(named: "core"), radius: 0.45, height: 1.6) { return .core }
        return nil
    }

    func entity(at point: CGPoint) -> Entity? {
        let r = ray(through: point)
        return root.scene?.raycast(origin: r.origin, direction: r.direction, length: 400).first?.entity
    }

    /// The agent under a view point: a click's answer.
    func agent(at point: CGPoint) -> String? {
        if Studio3DSpike.metal, let live {
            // RealityKit no longer updates, so its collision world is where people were built.
            // A person is a 0.3 m upright cylinder 1 m tall at their entity.
            let r = ray(through: point)
            var best: (id: String, t: Float)?
            for (id, p) in live.people where p.entity.isEnabled && isActive(agentFloor[id] ?? 0) {
                let base = p.entity.position(relativeTo: nil)
                for h in stride(from: Float(0.1), through: 1.0, by: 0.1) {
                    let c = base + [0, h, 0]
                    let t = simd_dot(c - r.origin, r.direction)
                    guard t > 0 else { continue }
                    let q = r.origin + r.direction * t
                    if simd_length(SIMD2(q.x - c.x, q.z - c.z)) < 0.3, abs(q.y - c.y) < 0.06, best == nil || t < best!.t { best = (id, t) }
                }
            }
            return best?.id
        }
        var e = entity(at: point)
        while let cur = e {
            if cur.name.hasPrefix("agent:") { return String(cur.name.dropFirst(6)) }
            e = cur.parent
        }
        return nil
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
        stylePlates()
    }

    /// The chosen person's plate in the accent colour, the rest in paper.
    func stylePlates() {
        let chosen: String? = if case .agent(let id)? = selection { "agent:" + id } else { nil }
        for p in plates {
            let on = p.entity.name == chosen
            p.label.backgroundColor = on ? .controlAccentColor : NSColor(calibratedRed: 0.98, green: 0.96, blue: 0.92, alpha: 0.95)
            p.label.textColor = on ? .white : NSColor(calibratedRed: 0.16, green: 0.13, blue: 0.11, alpha: 1)
        }
    }

    private func followPlates() {
        for p in plates {
            guard let pt = project(p.entity.position(relativeTo: nil) + [0, p.lift, 0]) else { continue }
            p.label.frame.origin = CGPoint(x: pt.x - p.label.frame.width / 2, y: pt.y + 4)
        }
    }

    /// The last finished frame with the plates drawn in, for DebugSnapshot.
    func capture() -> NSImage? {
        guard let t = target else { return nil }
        let w = t.width, h = t.height
        var bytes = [UInt8](repeating: 0, count: w * h * 4)
        t.getBytes(&bytes, bytesPerRow: w * 4, from: MTLRegionMake2D(0, 0, w, h), mipmapLevel: 0)
        let info = CGBitmapInfo(rawValue: CGImageAlphaInfo.premultipliedFirst.rawValue | CGBitmapInfo.byteOrder32Little.rawValue)
        guard let provider = CGDataProvider(data: Data(bytes) as CFData),
              let cg = CGImage(width: w, height: h, bitsPerComponent: 8, bitsPerPixel: 32, bytesPerRow: w * 4,
                               space: CGColorSpace(name: CGColorSpace.sRGB)!, bitmapInfo: info, provider: provider,
                               decode: nil, shouldInterpolate: false, intent: .defaultIntent) else { return nil }
        let out = NSImage(size: bounds.size)
        out.lockFocus()
        NSImage(cgImage: cg, size: bounds.size).draw(in: NSRect(origin: .zero, size: bounds.size))
        for p in plates where !p.label.isHidden {
            (p.label.backgroundColor ?? .white).setFill()
            NSBezierPath(roundedRect: p.label.frame, xRadius: 5, yRadius: 5).fill()
            let attrs: [NSAttributedString.Key: Any] = [.font: p.label.font ?? .systemFont(ofSize: 11),
                                                        .foregroundColor: p.label.textColor ?? .black]
            let s = NSAttributedString(string: p.label.stringValue, attributes: attrs)
            s.draw(at: NSPoint(x: p.label.frame.midX - s.size().width / 2, y: p.label.frame.midY - s.size().height / 2))
        }
        out.unlockFocus()
        return out
    }
}
