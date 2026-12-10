import AppKit
import RealityKit
import StormoKit

/// How the Studio 3D floor is looked at. Every angle is the same scene: only the camera changes.
enum Studio3DAngle: String, CaseIterable, Identifiable {
    /// The Studio cutaway: from the front, looking down at the back walls.
    case cutaway
    /// Straight down: the layout and who sits where.
    case top
    /// From a corner at the isometric angle: every room's walls and depth evenly.
    case isometric
    /// Dragging turns the floor; any angle.
    case orbit
    /// Every floor stacked with room between them: the whole building's structure at once.
    case exploded

    var id: String { rawValue }

    var title: String {
        switch self {
        case .cutaway: "Cutaway"
        case .top: "Top Down"
        case .isometric: "Isometric"
        case .orbit: "Free Orbit"
        case .exploded: "Exploded Floors"
        }
    }

    var symbol: String {
        switch self {
        case .cutaway: "rectangle.split.3x1"
        case .top: "square.grid.3x3"
        case .isometric: "cube"
        case .orbit: "rotate.3d"
        case .exploded: "square.stack.3d.up"
        }
    }

    /// Where each angle starts (yaw about the vertical, pitch above the floor), in radians.
    var home: (yaw: Float, pitch: Float) {
        switch self {
        case .cutaway: (0, atan2(6, 3.5))
        case .top: (0, .pi / 2 - 0.0005)
        case .isometric: (.pi / 4, atan(1 / sqrt(2)))
        case .orbit: (-0.45, 0.8)
        case .exploded: (.pi / 5, 0.5)
        }
    }

    private static let key = "office.studio3d.angle"
    static var saved: Studio3DAngle {
        #if DEBUG
        if let raw = ProcessInfo.processInfo.environment["STORMO_3D_ANGLE"], let a = Studio3DAngle(rawValue: raw) { return a }
        #endif
        return AppModel.defaults.string(forKey: key).flatMap(Studio3DAngle.init(rawValue:)) ?? .isometric
    }
    func save() { AppModel.defaults.set(rawValue, forKey: Self.key) }
}

/// A telephoto camera about a target: perspective (shadow maps want it) but far away with a narrow
/// lens, so it reads as orthographic at any angle.
struct Studio3DCamera {
    var target = SIMD3<Float>(0, 0, 0)
    var yaw: Float = 0
    var pitch: Float = 1
    /// Half the view's height in metres at the target.
    var halfHeight: Float = 5
    var distance: Float = 45
    var placed = false

    /// From the target towards the camera.
    var back: SIMD3<Float> { [sin(yaw) * cos(pitch), sin(pitch), cos(yaw) * cos(pitch)] }
    /// What is up on screen: the world's up, or (looking straight down) the far side of the floor.
    var up: SIMD3<Float> { pitch > 1.5 ? [-sin(yaw), 0, -cos(yaw)] : [0, 1, 0] }
    var basis: (right: SIMD3<Float>, up: SIMD3<Float>) {
        let fwd = -back
        let right = simd_normalize(simd_cross(fwd, up))
        return (right, simd_cross(right, fwd))
    }
}

extension Studio3DRenderView {
    // MARK: Camera

    /// The built floor's bounds: the camera frames them (on the first build, or when asked).
    func frameScene(_ bounds: (min: SIMD3<Float>, max: SIMD3<Float>), ground: Float = 0) {
        sceneBounds = bounds
        groundY = ground
        if cam.placed { refit(keepView: true) } else { home() }
    }

    /// Back to the angle's own view of the whole floor.
    func home() {
        finishSwitch()
        let h = angle.home
        cam.yaw = h.yaw
        cam.pitch = h.pitch
        cam.placed = true
        refit(keepView: false)
    }

    /// The zoom that shows the whole floor at this angle; centred on it unless `keepView`.
    func refit(keepView: Bool) {
        guard let b = sceneBounds else { return }
        let center = (b.min + b.max) / 2
        let (right, up) = cam.basis
        var lo = SIMD2<Float>(repeating: .infinity), hi = SIMD2<Float>(repeating: -.infinity)
        for x in [b.min.x, b.max.x] { for y in [b.min.y, b.max.y] { for z in [b.min.z, b.max.z] {
            let d = SIMD3(x, y, z) - center
            let p = SIMD2(simd_dot(d, right), simd_dot(d, up))
            lo = simd_min(lo, p)
            hi = simd_max(hi, p)
        } } }
        let aspect = Float(max(1, bounds.width) / max(1, bounds.height))
        fitHalfHeight = max((hi.y - lo.y) / 2, (hi.x - lo.x) / 2 / aspect) * 1.04
        cam.distance = max(45, simd_length(b.max - b.min) * 2.5)
        if !keepView {
            cam.target = center + right * (lo.x + hi.x) / 2 + up * (lo.y + hi.y) / 2
            cam.halfHeight = fitHalfHeight
        }
        applyCamera()
    }

    func applyCamera() {
        fovDegrees = 2 * atan(cam.halfHeight / cam.distance) * 180 / .pi
        if !Studio3DSpike.metal {
            camera.components.set(PerspectiveCameraComponent(near: 5, far: cam.distance + 200, fieldOfViewInDegrees: fovDegrees))
        }
        camera.look(at: cam.target, from: cam.target + cam.back * cam.distance, upVector: cam.up, relativeTo: nil)
        needsFrame = true
    }

    var isZoomed: Bool { cam.halfHeight < fitHalfHeight * 0.98 }

    /// Where a view point meets the floor (the current floor's level).
    func ground(at point: CGPoint) -> SIMD3<Float>? {
        let r = ray(through: point)
        guard abs(r.direction.y) > 1e-4 else { return nil }
        let t = (groundY - r.origin.y) / r.direction.y
        return t > 0 ? r.origin + r.direction * t : nil
    }

    /// Zooms by `factor` (above 1: closer), keeping the floor under `anchor` where it is.
    func zoom(by factor: CGFloat, at anchor: CGPoint? = nil) {
        let before = anchor.flatMap(ground(at:))
        cam.halfHeight = min(max(cam.halfHeight / Float(factor), 0.8), fitHalfHeight * 1.6)
        applyCamera()
        if let anchor, let before, let after = ground(at: anchor) {
            cam.target += before - after
            applyCamera()
        }
    }

    /// Moves the floor with the pointer: (dx, dy) in points, y down (AppKit event deltas).
    func pan(dx: CGFloat, dy: CGFloat) {
        let a = CGPoint(x: bounds.midX, y: bounds.midY)
        let b = CGPoint(x: a.x + dx, y: a.y - dy)
        guard let ga = ground(at: a), let gb = ground(at: b) else { return }
        cam.target += ga - gb
        applyCamera()
    }

    /// Turns the floor: dragging right turns it right, up tips it towards plan view.
    func orbit(dx: CGFloat, dy: CGFloat) {
        cam.yaw -= Float(dx) * 0.008
        cam.pitch = min(max(cam.pitch + Float(dy) * 0.006, 0.2), .pi / 2 - 0.0005)
        applyCamera()
    }

    // MARK: Mouse, trackpad, keys (as on the 2D floor: OfficeSKView, OfficeScene)

    /// A wheel zooms around the pointer; a trackpad moves the floor once zoomed in (with the
    /// whole floor in view it zooms), ⌘ always zooms. Pinching zooms, a two-finger double tap fits.
    override func scrollWheel(with e: NSEvent) {
        let p = convert(e.locationInWindow, from: nil)
        if e.hasPreciseScrollingDeltas, isZoomed || angle == .orbit, !e.modifierFlags.contains(.command) {
            if angle == .orbit, e.modifierFlags.contains(.option) {
                orbit(dx: -e.scrollingDeltaX, dy: e.scrollingDeltaY)
            } else {
                pan(dx: e.scrollingDeltaX, dy: e.scrollingDeltaY)
            }
            return
        }
        let step: CGFloat = e.hasPreciseScrollingDeltas ? 0.005 : 0.08
        zoom(by: exp(e.scrollingDeltaY * step), at: p)
    }

    override func magnify(with e: NSEvent) {
        zoom(by: 1 + e.magnification, at: convert(e.locationInWindow, from: nil))
    }

    override func smartMagnify(with e: NSEvent) { home() }

    /// Twisting two fingers turns the floor (any angle becomes a free orbit from where it is).
    override func rotate(with e: NSEvent) {
        cam.yaw += Float(e.rotation) * .pi / 180
        applyCamera()
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.mouseMoved, .activeInKeyWindow, .inVisibleRect], owner: self))
    }

    override func mouseMoved(with e: NSEvent) {
        (thing(at: convert(e.locationInWindow, from: nil)) != nil ? NSCursor.pointingHand : NSCursor.openHand).set()
    }

    override func mouseDown(with event: NSEvent) {
        if window?.firstResponder !== self { window?.makeFirstResponder(self) }
        dragging = false
        let p = convert(event.locationInWindow, from: nil)
        lastDrag = p
        pressOnFloor = thing(at: p) == nil
    }

    /// A press on open floor drags it (in Free Orbit it turns it; ⇧ or ⌘ still moves it).
    override func mouseDragged(with event: NSEvent) {
        guard pressOnFloor else { return }
        let p = convert(event.locationInWindow, from: nil)
        if !dragging, abs(p.x - lastDrag.x) + abs(p.y - lastDrag.y) < 2 { return }
        dragging = true
        NSCursor.closedHand.set()
        let moving = !event.modifierFlags.intersection([.shift, .command]).isEmpty
        if angle == .orbit, !moving {
            orbit(dx: p.x - lastDrag.x, dy: p.y - lastDrag.y)
        } else if let a = ground(at: lastDrag), let b = ground(at: p) {
            cam.target += a - b
            applyCamera()
        }
        lastDrag = p
    }

    /// Dragging with the right button (or ⌥) turns the floor at any angle.
    override func rightMouseDragged(with event: NSEvent) {
        orbit(dx: event.deltaX, dy: -event.deltaY)
    }

    override func mouseUp(with event: NSEvent) {
        if dragging {
            dragging = false
            NSCursor.openHand.set()
            return
        }
        let hit = thing(at: convert(event.locationInWindow, from: nil))
        if event.clickCount == 2 {
            if case .agent(let id)? = hit {
                selection = hit
                onSelect?(hit)
                onOpen?(id)
            } else if hit == nil {
                home()
            }
            return
        }
        selection = hit == selection ? nil : hit
        onSelect?(selection)
    }

    override func rightMouseDown(with event: NSEvent) {
        guard case .agent(let id)? = thing(at: convert(event.locationInWindow, from: nil)), let menu = menuForAgent?(id) else { return }
        NSMenu.popUpContextMenu(menu, with: event, for: self)
    }

    override func keyDown(with event: NSEvent) {
        switch event.keyCode {
        case 53 where selection != nil:  // Escape
            selection = nil
            onSelect?(nil)
        case 36, 76:  // Return, Enter
            if case .agent(let id)? = selection { onOpen?(id) } else { super.keyDown(with: event) }
        case 123: orbit(dx: -40, dy: 0)  // ← → turn, ↑ ↓ tip
        case 124: orbit(dx: 40, dy: 0)
        case 125: orbit(dx: 0, dy: -30)
        case 126: orbit(dx: 0, dy: 30)
        default: super.keyDown(with: event)
        }
    }
}

/// The Office's handle on the 3D floor's camera, for its toolbar.
@MainActor final class Studio3DController {
    weak var view: Studio3DRenderView?
    func zoom(by factor: CGFloat) { view?.zoom(by: factor) }
    func fit() { view?.home() }
}

#if DEBUG
extension Studio3DRenderView {
    /// STORMO_3D_EVENTTEST: real AppKit events through the window, as a mouse and a wheel send
    /// them: a click on a person's name label, a drag on open floor, a wheel turn.
    func eventTest() {
        guard let window else { print("3d-events: no window"); return }
        func send(_ type: NSEvent.EventType, _ p: CGPoint, clicks: Int = 1) {
            let w = convert(p, to: nil)
            if let e = NSEvent.mouseEvent(with: type, location: w, modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                                          windowNumber: window.windowNumber, context: nil, eventNumber: 0, clickCount: clicks, pressure: 1) {
                window.sendEvent(e)
            }
        }
        // A click on the first visible person's label.
        if let p = plates.first(where: { !$0.label.isHidden && $0.entity.name.hasPrefix("agent:") }) {
            let c = CGPoint(x: p.label.frame.midX, y: p.label.frame.midY)
            send(.leftMouseDown, c)
            send(.leftMouseUp, c)
            print("3d-events: label \(p.entity.name) clicked → selection \(String(describing: selection))")
        }
        // A drag on open floor.
        let start = stride(from: 0.1, through: 0.9, by: 0.1).lazy.map { CGPoint(x: self.bounds.width * $0, y: self.bounds.height * 0.5) }
            .first { self.thing(at: $0) == nil && self.ground(at: $0) != nil } ?? CGPoint(x: bounds.midX, y: bounds.midY)
        let before = cam.target
        send(.leftMouseDown, start)
        for i in 1...6 { send(.leftMouseDragged, CGPoint(x: start.x + CGFloat(i) * 20, y: start.y + CGFloat(i) * 8)) }
        send(.leftMouseUp, CGPoint(x: start.x + 120, y: start.y + 48))
        print("3d-events: drag moved the target by \(cam.target - before)")
        // A wheel turn (three lines) over the middle.
        let half = cam.halfHeight
        let w = convert(CGPoint(x: bounds.midX, y: bounds.midY), to: nil)
        if let cg = CGEvent(scrollWheelEvent2Source: nil, units: .line, wheelCount: 1, wheel1: 3, wheel2: 0, wheel3: 0) {
            cg.location = CGPoint(x: window.frame.minX + w.x, y: (NSScreen.screens.first?.frame.height ?? 0) - (window.frame.minY + w.y))
            // Routed as the window routes it: to whatever its hit test finds under the pointer.
            let target = window.contentView?.hitTest(window.contentView!.convert(w, from: nil))
            print("3d-events: the wheel goes to \(target.map { String(describing: type(of: $0)) } ?? "nothing")")
            if let e = NSEvent(cgEvent: cg) { target?.scrollWheel(with: e) }
        }
        print("3d-events: wheel zoomed half-height \(half) → \(cam.halfHeight)")
    }
}
#endif
