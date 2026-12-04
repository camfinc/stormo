import SpriteKit
import StormoKit

/// A compact gradient mask per window keeps even a large floor sparse. The local hour
/// changes the tint and opacity of the masks without rasterizing the floor again.
final class DaylightLayer: SKNode {
    private var hour: Int?
    private var still = false
    private let size: CGSize
    private let windows: [[CGRect]]

    func matches(_ plan: FloorPlan) -> Bool {
        size == plan.size && windows == plan.offices.map(\.windows)
    }

    init(plan: FloorPlan) {
        size = plan.size
        windows = plan.offices.map(\.windows)
        super.init()
        zPosition = 0.3
        for office in plan.offices {
            var floor = office.rect
            floor.origin.y += FloorPlan.wallFaceHeight
            floor.size.height -= FloorPlan.wallFaceHeight
            for window in office.windows {
                let vertical = window.height > window.width
                let start: CGPoint
                let end: CGPoint
                let drift: CGPoint
                if vertical {
                    let left = window.midX < floor.midX
                    let x = left ? floor.minX : floor.maxX
                    start = CGPoint(x: x, y: window.minY)
                    end = CGPoint(x: x, y: window.maxY)
                    drift = CGPoint(x: left ? 84 : -84, y: 30)
                } else {
                    let top = window.midY < floor.midY
                    let y = top ? floor.minY : floor.maxY
                    start = CGPoint(x: window.minX, y: y)
                    end = CGPoint(x: window.maxX, y: y)
                    drift = CGPoint(x: 22, y: top ? 88 : -88)
                }
                // A sheared elliptical wash follows the inward light vector. Its entire
                // perimeter (including the window-side edge) reaches zero alpha before clipping.
                let center = CGPoint(x: (start.x + end.x + drift.x) / 2,
                                     y: (start.y + end.y + drift.y) / 2)
                let axial = CGPoint(x: drift.x / 2, y: drift.y / 2)
                let span = CGPoint(x: (end.x - start.x) / 2, y: (end.y - start.y) / 2)
                let extentX = hypot(axial.x, span.x), extentY = hypot(axial.y, span.y)
                let rect = CGRect(x: center.x - extentX, y: center.y - extentY,
                                  width: extentX * 2, height: extentY * 2).intersection(floor)
                guard !rect.isEmpty, !rect.isNull else { continue }
                let mask = Art.texture(rect.size) { ctx in
                    ctx.translateBy(x: -rect.minX, y: -rect.minY)
                    ctx.clip(to: floor)
                    ctx.concatenate(CGAffineTransform(a: axial.x, b: axial.y, c: span.x, d: span.y,
                                                      tx: center.x, ty: center.y))
                    let gradient = CGGradient(colorsSpace: CGColorSpaceCreateDeviceRGB(),
                                              colors: [Art.color("#ffffff"), Art.color("#ffffff", 0.66),
                                                       Art.color("#ffffff", 0.18), Art.color("#ffffff", 0)] as CFArray,
                                              locations: [0, 0.35, 0.72, 1])!
                    ctx.drawRadialGradient(gradient, startCenter: CGPoint(x: -0.35, y: 0), startRadius: 0,
                                           endCenter: .zero, endRadius: 1, options: [])
                }
                let beam = Art.sprite(mask, at: rect, floorHeight: plan.size.height)
                beam.colorBlendFactor = 1
                beam.blendMode = .add
                addChild(beam)
            }
        }
    }

    func update(now: Int64, zone: String?, still: Bool) {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = zone.flatMap(TimeZone.init(identifier:)) ?? .current
        let next = calendar.component(.hour, from: Date(timeIntervalSince1970: Double(now) / 1000))
        guard hour != next || self.still != still else { return }
        self.still = still
        let tint = OfficeTheme.daylight(hour: next)
        for case let beam as SKSpriteNode in children {
            beam.removeAction(forKey: "sun")
            if hour == nil || still {
                beam.color = Art.nsColor(tint.hex)
                beam.alpha = tint.alpha
            } else {
                beam.run(.group([.colorize(with: Art.nsColor(tint.hex), colorBlendFactor: 1, duration: 1),
                                 .fadeAlpha(to: tint.alpha, duration: 1)]), withKey: "sun")
            }
        }
        hour = next
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }
}

@MainActor private enum AtmosphereArt {
    static let radial = Art.texture(CGSize(width: 64, height: 64)) { ctx in
        Art.glow(ctx, center: CGPoint(x: 32, y: 32), radius: 32, Art.color("#ffffff"))
    }

    static func glow(_ hex: String, width: CGFloat, height: CGFloat) -> SKSpriteNode {
        let node = SKSpriteNode(texture: radial, size: CGSize(width: width, height: height))
        node.color = Art.nsColor(hex)
        node.colorBlendFactor = 1
        node.blendMode = .add
        return node
    }

    static func breathe(_ node: SKNode, low: CGFloat, high: CGFloat, duration: Double) {
        let cycle = [high, low].map { target in
            let fade = SKAction.fadeAlpha(to: target, duration: duration)
            fade.timingMode = .easeInEaseOut
            return fade
        }
        node.run(.repeatForever(.sequence(cycle)), withKey: "pulse")
    }
}

final class DeskLightNode: SKNode {
    private let pool = AtmosphereArt.glow("#ffedd5", width: 165, height: 100)
    private let bounce: SKSpriteNode
    private var mode: OfficeMode?
    private var still = false

    init(hue: String) {
        bounce = AtmosphereArt.glow(hue, width: 124, height: 68)
        super.init()
        zPosition = 1.5
        bounce.position.y = 10
        addChild(pool)
        addChild(bounce)
    }

    func update(_ mode: OfficeMode, still: Bool) {
        guard self.mode != mode || self.still != still else { return }
        self.mode = mode
        self.still = still
        pool.removeAction(forKey: "pulse")
        pool.color = Art.nsColor(mode.needsAttention ? "#f87171" : "#ffedd5")
        bounce.alpha = mode == .busy ? 0.14 : 0
        switch mode {
        case .busy: pool.alpha = 0.24
        case .idle, .arriving: pool.alpha = 0.06
        case .alert, .down:
            pool.alpha = 0.16
            if !still { AtmosphereArt.breathe(pool, low: 0.10, high: 0.22, duration: 1.6) }
        case .away, .unknown: pool.alpha = 0
        }
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }
}

final class RackHalo: SKNode {
    override init() {
        super.init()
        zPosition = 1.6
        addChild(AtmosphereArt.glow("#818cf8", width: 170, height: 112))
        addChild(AtmosphereArt.glow("#2dd4bf", width: 104, height: 82))
    }

    func update(active: Bool, still: Bool) {
        if active && !still {
            guard action(forKey: "pulse") == nil else { return }
            alpha = 0.12
            AtmosphereArt.breathe(self, low: 0.09, high: 0.2, duration: 1.8)
        } else {
            removeAction(forKey: "pulse")
            alpha = active ? 0.14 : 0.06
        }
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }
}

final class EspressoSteam: SKNode {
    func update(still: Bool) {
        if still {
            removeAllChildren()
            return
        }
        guard children.isEmpty else { return }
        zPosition = 4
        for i in 0..<3 {
            let wisp = AtmosphereArt.glow("#fff5eb", width: 5, height: 8)
            let base = CGPoint(x: CGFloat(i - 1) * 2, y: 0)
            wisp.alpha = 0
            addChild(wisp)
            let rise = SKAction.group([.moveBy(x: CGFloat(i - 1) * 1.5, y: 13, duration: 3),
                                       .sequence([.fadeAlpha(to: 0.17, duration: 1), .fadeOut(withDuration: 2)])])
            wisp.run(.sequence([.wait(forDuration: Double(i)), .repeatForever(.sequence([.move(to: base, duration: 0), rise]))]))
        }
    }
}

final class ConduitNode: SKNode {
    private let route: CGPath
    private let packets: [SKSpriteNode]
    private let stops: [CGPoint]
    private let duration: TimeInterval
    private var still: Bool?

    init(points: [CGPoint], hue: String, studio: Bool = false) {
        var turns = [CGPoint]()
        for point in points where point != turns.last {
            if turns.count >= 2 {
                let a = turns[turns.count - 2], b = turns[turns.count - 1]
                if (a.x == b.x && b.x == point.x) || (a.y == b.y && b.y == point.y) { turns.removeLast() }
            }
            turns.append(point)
        }
        let path = CGMutablePath()
        path.move(to: turns[0])
        for i in turns.indices.dropFirst().dropLast() {
            let a = turns[i - 1], b = turns[i], c = turns[i + 1]
            let radius = min(10, hypot(a.x - b.x, a.y - b.y) / 2, hypot(b.x - c.x, b.y - c.y) / 2)
            path.addArc(tangent1End: b, tangent2End: c, radius: radius)
        }
        path.addLine(to: turns.last!)
        route = path
        duration = max(2.4, Double(Polyline.length(turns)) / 120)
        let segments = zip(turns, turns.dropFirst()).sorted { lhs, rhs in
            hypot(lhs.0.x - lhs.1.x, lhs.0.y - lhs.1.y) > hypot(rhs.0.x - rhs.1.x, rhs.0.y - rhs.1.y)
        }
        stops = segments.prefix(2).map { CGPoint(x: ($0.x + $1.x) / 2, y: ($0.y + $1.y) / 2) }
        packets = (0..<2).map { _ in
            studio ? AtmosphereArt.glow("#67e8f9", width: 14, height: 14) : AtmosphereArt.glow(hue, width: 12, height: 12)
        }
        super.init()
        zPosition = studio ? 1.4 : 8.5
        let trace = SKShapeNode(path: route)
        if studio {
            let bloom = SKShapeNode(path: route)
            bloom.lineWidth = 6.5
            bloom.strokeColor = Art.nsColor("#38bdf8", 0.24)
            bloom.lineCap = .round
            bloom.lineJoin = .round
            bloom.zPosition = -0.1
            addChild(bloom)
            trace.lineWidth = 2.2
            trace.strokeColor = (NSColor(cgColor: Art.mix("#2dd4bf", "#818cf8", 0.45)) ?? Art.nsColor("#2dd4bf")).withAlphaComponent(0.90)
            trace.lineCap = .round
            trace.lineJoin = .round
        } else {
            trace.lineWidth = 2
            trace.strokeColor = Art.nsColor(hue, 0.36)
        }
        addChild(trace)
        for packet in packets {
            packet.zPosition = 0.2
            addChild(packet)
        }
    }

    func update(still: Bool) {
        guard self.still != still else { return }
        self.still = still
        for (i, packet) in packets.enumerated() {
            packet.removeAllActions()
            if still {
                packet.position = stops[i % stops.count]
                packet.alpha = 0.55
            } else {
                packet.alpha = 0
                packet.run(.sequence([.wait(forDuration: duration * Double(i) / Double(packets.count)),
                                      .fadeAlpha(to: 0.9, duration: 0),
                                      .repeatForever(.follow(route, asOffset: false, orientToPath: false, duration: duration))]))
            }
        }
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }
}
