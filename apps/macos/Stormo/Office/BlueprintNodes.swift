import AppKit
import CoreImage
import SpriteKit
import StormoKit

/// A precision drawing uses ink for information and reserves saturated colour for state and links.
private enum BlueprintInk {
    static let graphite = "#1c1f26"
    static let vellum = "#f3efe6"
    static let pill = "#f7f4ec"
    static let portrait = "#ebe6da"
    static let idle = "#10b981"
    static let busy = "#6366f1"
    static let arriving = "#d97706"
    static let bad = "#ef4444"
    static let off = "#9ca3af"
    static let teal = "#2dd4bf"

    static func ring(_ mode: OfficeMode) -> String {
        switch mode {
        case .idle: idle
        case .busy: busy
        case .arriving: arriving
        case .alert, .down: bad
        case .away, .unknown: off
        }
    }

    // Callers may supply the standard office palette rather than the blueprint palette.
    static func statusInk(_ ring: String) -> String {
        switch ring.lowercased() {
        case idle, OfficePalette.ok: "#15803d"
        case busy, OfficePalette.busy: "#4338ca"
        case arriving, OfficePalette.warn, OfficePalette.gold: "#b45309"
        case bad, OfficePalette.bad: "#b91c1c"
        default: "#52525b"
        }
    }

    static func dot(_ color: String) -> String {
        switch color.lowercased() {
        case OfficePalette.ok: idle
        case OfficePalette.busy: busy
        case OfficePalette.warn: arriving
        case OfficePalette.bad: bad
        case OfficePalette.off: off
        case OfficePalette.gold: "#ca8a04"
        default: color
        }
    }
}

/// Avatars as ink: monochrome and a little harder, as a drawing would show a person.
@MainActor enum InkPortrait {
    private static var cache: [ObjectIdentifier: NSImage] = [:]
    private static let context = CIContext(options: [.useSoftwareRenderer: false])

    static func of(_ image: NSImage) -> NSImage {
        let key = ObjectIdentifier(image)
        if let done = cache[key] { return done }
        guard let cg = image.cgImage(forProposedRect: nil, context: nil, hints: nil) else { return image }
        var ci = CIImage(cgImage: cg)
        if let noir = CIFilter(name: "CIPhotoEffectNoir") {
            noir.setValue(ci, forKey: kCIInputImageKey)
            ci = noir.outputImage ?? ci
        }
        if let controls = CIFilter(name: "CIColorControls") {
            controls.setValue(ci, forKey: kCIInputImageKey)
            controls.setValue(1.35, forKey: kCIInputContrastKey)
            controls.setValue(0.04, forKey: kCIInputBrightnessKey)
            ci = controls.outputImage ?? ci
        }
        guard let out = context.createCGImage(ci, from: ci.extent) else { return image }
        let ink = NSImage(cgImage: out, size: image.size)
        if cache.count > 64 { cache.removeAll() }
        cache[key] = ink
        return ink
    }
}

final class BlueprintTokenNode: SKNode {
    let agentID: String
    private let portrait = SKSpriteNode()
    private struct Appearance: Equatable {
        let name: String
        let avatarID: ObjectIdentifier?
        let mode: OfficeMode
        let hue: String
        let selected: Bool
    }
    private var appearance: Appearance?

    init(agentID: String) {
        self.agentID = agentID
        super.init()
        name = "agent:\(agentID)"
        isAccessibilityElement = true
        accessibilityRole = NSAccessibility.Role.button.rawValue
        addChild(portrait)
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }

    func configure(name: String, avatar: NSImage?, mode: OfficeMode, hue: String, selected: Bool) {
        let next = Appearance(name: name, avatarID: avatar.map(ObjectIdentifier.init), mode: mode, hue: hue, selected: selected)
        guard next != appearance else { return }
        appearance = next
        accessibilityLabel = "\(name), \(mode.label)"
        // A transparent margin leaves room for the busy halo and the optional focus ring.
        let size = CGSize(width: 60, height: 60)
        let center = CGPoint(x: 30, y: 30)
        let face = CGRect(x: 13, y: 13, width: 34, height: 34)
        let ring = BlueprintInk.ring(mode)
        let muted = mode == .away || mode == .unknown
        portrait.texture = Art.texture(size) { ctx in
            if mode == .busy {
                Art.glow(ctx, center: center, radius: 29, Art.color(ring, 0.46))
            }
            if selected {
                Art.shadowed(ctx, blur: 3, offset: CGSize(width: 0, height: 1.5), alpha: 0.18) {
                    ctx.setStrokeColor(Art.color(BlueprintInk.graphite))
                    ctx.setLineWidth(2)
                    ctx.strokeEllipse(in: CGRect(x: 4, y: 4, width: 52, height: 52))
                }
            }

            // The nominal token diameter is 44pt: 34pt face, 1pt paper gap, and 4pt state ring.
            Art.circle(ctx, center, 18, Art.color(BlueprintInk.vellum))
            ctx.saveGState()
            ctx.addEllipse(in: face)
            ctx.clip()
            Art.circle(ctx, center, 17, Art.color(BlueprintInk.portrait))
            if let avatar = avatar.map(InkPortrait.of), avatar.size.width > 0, avatar.size.height > 0 {
                let scale = max(face.width / avatar.size.width, face.height / avatar.size.height) * 1.04
                let frame = CGRect(center: center, size: CGSize(width: avatar.size.width * scale, height: avatar.size.height * scale))
                avatar.draw(in: frame, from: .zero, operation: .sourceOver, fraction: 1, respectFlipped: true, hints: nil)
            } else {
                let initials = String(name.split(whereSeparator: { $0.isWhitespace }).compactMap(\.first).prefix(2)).uppercased()
                let t = Art.attributed(initials.isEmpty ? "?" : initials, Art.font(15, weight: .heavy), Art.nsColor(BlueprintInk.graphite), kern: -0.25)
                let s = t.size()
                Art.text(t, at: CGPoint(x: center.x - s.width / 2, y: center.y - s.height / 2))
            }
            ctx.restoreGState()

            ctx.setStrokeColor(Art.color(BlueprintInk.graphite, 0.64))
            ctx.setLineWidth(0.8)
            ctx.strokeEllipse(in: face.insetBy(dx: 0.4, dy: 0.4))
            ctx.saveGState()
            ctx.setStrokeColor(Art.color(ring, muted ? 0.7 : 1))
            ctx.setLineWidth(4)
            if muted { ctx.setLineDash(phase: 0, lengths: [6, 4]) }
            ctx.strokeEllipse(in: CGRect(x: 10, y: 10, width: 40, height: 40))
            ctx.restoreGState()
        }
        portrait.size = size
    }
}

enum BlueprintLabelArt: OfficeOverlayArt {
    nonisolated(unsafe) private static var cache: [String: SKTexture] = [:]

    private static func cached(_ key: String, _ draw: () -> SKTexture) -> SKTexture {
        if let texture = cache[key] { return texture }
        let texture = draw()
        if cache.count >= 400 { cache.removeAll(keepingCapacity: true) }
        cache[key] = texture
        return texture
    }

    private static func panel(_ ctx: CGContext, _ rect: CGRect, fill: String = BlueprintInk.vellum,
                              alpha: CGFloat = 1, radius: CGFloat = 4, lineWidth: CGFloat = 1) {
        Art.fill(ctx, rect, Art.color(fill, alpha), radius: radius)
        Art.stroke(ctx, rect, Art.color(BlueprintInk.graphite), width: lineWidth, radius: radius)
    }

    private static func label(_ value: String, size: CGFloat, weight: NSFont.Weight = .semibold,
                              color: String = BlueprintInk.graphite, mono: Bool = false, kern: CGFloat = 0) -> NSAttributedString {
        Art.attributed(value, Art.font(size, weight: weight, mono: mono), Art.nsColor(color), kern: kern)
    }

    /// A drawing's caption under a token: the name in small mono capitals with a dot in the mode's
    /// colour, on a scrap of vellum so it reads over lines. The full tag is for hover and selection.
    static func caption(name: String, ring: String) -> SKTexture {
        cached("caption|\(name)|\(ring)") {
            let n = label(name.uppercased(), size: 9.5, weight: .semibold, mono: true, kern: 0.8)
            let size = CGSize(width: min(n.size().width, 120) + 22, height: n.size().height + 6)
            return Art.texture(size) { ctx in
                Art.fill(ctx, CGRect(origin: .zero, size: size).insetBy(dx: 1, dy: 1), Art.color(BlueprintInk.vellum, 0.9), radius: 2)
                Art.circle(ctx, CGPoint(x: 7, y: size.height / 2), 2.6, Art.color(ring))
                Art.text(n, at: CGPoint(x: 13, y: (size.height - n.size().height) / 2), maxWidth: 120)
            }
        }
    }

    /// The SWARM CORE callout's text: what the live links are doing.
    static func callout(_ lines: [String]) -> SKTexture {
        cached("callout|\(lines.joined(separator: "|"))") {
            let texts = lines.enumerated().map { i, t in label(t, size: i == 0 ? 9 : 8.5, weight: i == 0 ? .semibold : .medium, mono: true, kern: 0.6) }
            let width = (texts.map { $0.size().width }.max() ?? 0) + 4
            let height = texts.reduce(CGFloat(0)) { $0 + $1.size().height + 1 } + 2
            return Art.texture(CGSize(width: width, height: height)) { ctx in
                var y: CGFloat = 1
                for t in texts {
                    Art.text(t, at: CGPoint(x: 2, y: y))
                    y += t.size().height + 1
                }
            }
        }
    }

    static func tag(name: String, status: String, ring: String, stacked: Bool) -> SKTexture {
        cached("tag|\(name)|\(status)|\(ring)|\(stacked)") {
            let n = label(name, size: 11, weight: .bold)
            let s = label(status, size: stacked ? 10 : 11, color: BlueprintInk.statusInk(ring))
            let nw = min(n.size().width, 150), sw = min(s.size().width, stacked ? 124 : 150)
            let gap: CGFloat = 7
            let contentWidth = stacked ? max(nw, sw) : nw + gap + sw
            let size = CGSize(width: contentWidth + 18, height: stacked ? 42 : 28)
            return Art.texture(size) { ctx in
                let r = CGRect(origin: .zero, size: size).insetBy(dx: 2, dy: 2)
                Art.shadowed(ctx, blur: 2, offset: CGSize(width: 0, height: 1), alpha: 0.18) {
                    panel(ctx, r, fill: BlueprintInk.pill, alpha: 0.95, radius: 6)
                }
                if stacked {
                    let total = n.size().height + 1 + s.size().height
                    let top = r.midY - total / 2
                    Art.text(n, at: CGPoint(x: r.midX - nw / 2, y: top), maxWidth: nw)
                    Art.text(s, at: CGPoint(x: r.midX - sw / 2, y: top + n.size().height + 1), maxWidth: sw)
                } else {
                    Art.text(n, at: CGPoint(x: r.minX + 7, y: r.midY - n.size().height / 2), maxWidth: nw)
                    Art.text(s, at: CGPoint(x: r.minX + 7 + nw + gap, y: r.midY - s.size().height / 2), maxWidth: sw)
                }
            }
        }
    }

    static func clock(city: String, time: String, size: CGSize) -> SKTexture {
        cached("clock|\(city)|\(time)|\(size.width)|\(size.height)") {
            Art.texture(size) { ctx in
                let module = CGRect(origin: .zero, size: size)
                Art.fill(ctx, module, Art.color(BlueprintInk.vellum), radius: 3)
                let radius = min(11, (size.height - 4) / 2)
                guard radius > 0 else { return }
                let center = CGPoint(x: radius + 2, y: size.height / 2)
                let ink = Art.color(BlueprintInk.graphite)
                ctx.setStrokeColor(ink)
                ctx.setLineWidth(1.2)
                ctx.strokeEllipse(in: CGRect(center: center, size: CGSize(width: 2 * radius, height: 2 * radius)))
                func point(_ progress: CGFloat, length: CGFloat) -> CGPoint {
                    let angle = progress * 2 * .pi - .pi / 2
                    return CGPoint(x: center.x + cos(angle) * length, y: center.y + sin(angle) * length)
                }
                for tick in 0..<12 {
                    let p = CGFloat(tick) / 12
                    let major = tick % 3 == 0
                    Art.line(ctx, point(p, length: radius - 1.9), point(p, length: radius - (major ? 4 : 3.1)), ink, width: major ? 0.9 : 0.65)
                }
                let parts = time.split(separator: ":")
                if parts.count == 2, let hour = Int(parts[0]), let minute = Int(parts[1]),
                   (0..<24).contains(hour), (0..<60).contains(minute) {
                    let m = CGFloat(minute) / 60
                    Art.line(ctx, center, point((CGFloat(hour % 12) + m) / 12, length: radius * 0.48), ink, width: 1.35)
                    Art.line(ctx, center, point(m, length: radius * 0.76), ink, width: 0.85)
                    Art.circle(ctx, center, 1.1, ink)
                }

                let cityText = label(city.uppercased(), size: 7, weight: .bold, mono: true, kern: 0.4)
                let readout = label(time, size: 8.5, color: "#4a4f5a", mono: true)
                let left = center.x + radius + 3
                let width = max(0, size.width - left - 2)
                @MainActor func fit(_ t: NSAttributedString, y: CGFloat) {
                    guard width > 0, t.size().width > 0 else { return }
                    ctx.saveGState()
                    ctx.translateBy(x: left, y: y)
                    ctx.scaleBy(x: min(1, width / t.size().width), y: 1)
                    Art.text(t, at: .zero)
                    ctx.restoreGState()
                }
                let top = (size.height - cityText.size().height - readout.size().height - 1) / 2
                fit(cityText, y: top)
                fit(readout, y: top + cityText.size().height + 1)
            }
        }
    }

    static func room(name: String, hue: String, summary s: RoomSummary) -> SKTexture {
        cached("room|\(name)|\(hue)|\(s.working)|\(s.idle)|\(s.attention)|\(s.offShift)|\(s.toReview)") {
            let title = label(name.uppercased(), size: 13, weight: .bold, mono: true, kern: 0.5)
            let counts = [(s.working, BlueprintInk.busy), (s.idle, BlueprintInk.idle), (s.attention, BlueprintInk.bad),
                          (s.offShift, BlueprintInk.off), (s.toReview, "#ca8a04")].filter { $0.0 > 0 }
            let numbers = counts.map { label(String($0.0), size: 15, weight: .bold, mono: true) }
            let empty = label("nobody here", size: 11, color: "#4a4f5a")
            let row = counts.isEmpty ? empty.size().width : numbers.reduce(CGFloat(0)) { $0 + 12 + $1.size().width } + CGFloat(counts.count - 1) * 12
            let size = CGSize(width: max(title.size().width, row) + 34, height: 66)
            return Art.texture(size) { ctx in
                let r = CGRect(origin: .zero, size: size).insetBy(dx: 2, dy: 2)
                panel(ctx, r, alpha: 0.96, radius: 5, lineWidth: 1.5)
                Art.fill(ctx, CGRect(x: r.minX + 5, y: r.minY + 7, width: 3, height: r.height - 14), Art.color(hue, 0.85), radius: 1)
                let left = r.minX + 15
                Art.text(title, at: CGPoint(x: left, y: r.minY + 10))
                Art.line(ctx, CGPoint(x: left, y: r.minY + 30), CGPoint(x: r.maxX - 12, y: r.minY + 30), Art.color(BlueprintInk.graphite, 0.2), width: 0.7)
                var x = left
                let y = r.minY + 36
                if counts.isEmpty { Art.text(empty, at: CGPoint(x: x, y: y + 2)) }
                for (index, (_, color)) in counts.enumerated() {
                    let n = numbers[index]
                    Art.circle(ctx, CGPoint(x: x + 4, y: y + n.size().height / 2), 3.5, Art.color(color))
                    Art.text(n, at: CGPoint(x: x + 12, y: y))
                    x += 12 + n.size().width + 12
                }
            }
        }
    }

    static func bubble(_ text: String, thinking: Bool) -> SKTexture {
        cached("bubble|\(text)|\(thinking)") {
            let t = label(text, size: 10, weight: .bold)
            let w = min(200, max(12, t.size().width))
            let size = CGSize(width: w + 18, height: t.size().height + 15)
            return Art.texture(size) { ctx in
                let r = CGRect(x: 2, y: 1.5, width: size.width - 4, height: size.height - 8)
                let path = CGMutablePath()
                let rad: CGFloat = 4
                path.move(to: CGPoint(x: r.minX + rad, y: r.minY))
                path.addArc(tangent1End: CGPoint(x: r.maxX, y: r.minY), tangent2End: CGPoint(x: r.maxX, y: r.maxY), radius: rad)
                path.addArc(tangent1End: CGPoint(x: r.maxX, y: r.maxY), tangent2End: CGPoint(x: r.minX, y: r.maxY), radius: rad)
                path.addLine(to: CGPoint(x: r.minX + 15, y: r.maxY))
                path.addLine(to: CGPoint(x: r.minX + 7, y: r.maxY + 4))
                path.addLine(to: CGPoint(x: r.minX + 7, y: r.maxY))
                path.addArc(tangent1End: CGPoint(x: r.minX, y: r.maxY), tangent2End: CGPoint(x: r.minX, y: r.minY), radius: rad)
                path.addArc(tangent1End: r.origin, tangent2End: CGPoint(x: r.maxX, y: r.minY), radius: rad)
                path.closeSubpath()
                ctx.setFillColor(Art.color(thinking ? "#eef2ff" : BlueprintInk.pill))
                ctx.setStrokeColor(Art.color(BlueprintInk.graphite))
                ctx.setLineWidth(1.1)
                ctx.setLineJoin(.round)
                ctx.addPath(path)
                ctx.drawPath(using: .fillStroke)
                Art.text(t, at: CGPoint(x: r.minX + 7, y: r.midY - t.size().height / 2), maxWidth: w)
            }
        }
    }

    static func marker(_ text: String, alert: Bool) -> SKTexture {
        cached("marker|\(text)|\(alert)") {
            let t = label(text, size: 11, weight: .heavy, color: alert ? "#ffffff" : BlueprintInk.graphite, mono: true)
            let size = CGSize(width: max(20, t.size().width + 10) + 4, height: 24)
            return Art.texture(size) { ctx in
                let r = CGRect(origin: .zero, size: size).insetBy(dx: 2, dy: 2)
                panel(ctx, r, fill: alert ? "#dc2626" : "#ca8a04", radius: 3)
                Art.text(t, at: CGPoint(x: r.midX - t.size().width / 2, y: r.midY - t.size().height / 2))
            }
        }
    }

    static func rackSub(_ text: String, color: String, width: CGFloat) -> SKTexture {
        cached("sub|\(text)|\(color)|\(width)") {
            let t = label(text, size: 9.5, mono: true)
            let size = CGSize(width: width, height: t.size().height + 4)
            return Art.texture(size) { ctx in
                let w = max(0, min(t.size().width, width - 44))
                guard w > 0 else { return }
                let r = CGRect(x: (width - w - 14) / 2, y: 0.5, width: w + 14, height: size.height - 1)
                panel(ctx, r, radius: 2, lineWidth: 0.7)
                Art.circle(ctx, CGPoint(x: r.minX + 5, y: r.midY), 2, Art.color(BlueprintInk.dot(color)))
                Art.text(t, at: CGPoint(x: r.minX + 10, y: r.midY - t.size().height / 2), maxWidth: w)
            }
        }
    }

    static func blade(_ id: String, color: String, size: CGSize) -> SKTexture {
        cached("blade|\(id)|\(color)|\(size.width)|\(size.height)") {
            Art.texture(size) { ctx in
                panel(ctx, CGRect(origin: .zero, size: size), fill: BlueprintInk.portrait, radius: 2, lineWidth: 0.8)
                Art.circle(ctx, CGPoint(x: 6, y: size.height / 2), 2.4, Art.color(BlueprintInk.dot(color)))
                let t = label(id.uppercased(), size: 8, mono: true)
                Art.text(t, at: CGPoint(x: 12, y: size.height / 2 - t.size().height / 2), maxWidth: max(0, size.width - 15))
            }
        }
    }

    static let robotTexture: SKTexture = Art.texture(CGSize(width: 30, height: 34)) { ctx in
        let ink = Art.color(BlueprintInk.graphite), paper = Art.color(BlueprintInk.vellum)
        @MainActor func line(_ x: CGFloat, _ y: CGFloat, _ endX: CGFloat, _ endY: CGFloat) {
            Art.line(ctx, CGPoint(x: x, y: y), CGPoint(x: endX, y: endY), ink, width: 1.2)
        }
        @MainActor func box(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat, radius: CGFloat = 1) {
            panel(ctx, CGRect(x: x, y: y, width: w, height: h), radius: radius, lineWidth: 1.2)
        }
        // Antenna, rectangular head, small ear receivers and neck.
        line(14, 4, 14, 7)
        Art.circle(ctx, CGPoint(x: 14, y: 2.8), 1.8, ink)
        Art.circle(ctx, CGPoint(x: 14, y: 2.8), 0.7, paper)
        box(4, 10, 3, 5)
        box(21, 10, 3, 5)
        box(6, 7, 16, 10, radius: 2)
        Art.circle(ctx, CGPoint(x: 11, y: 11.5), 1.1, ink)
        Art.circle(ctx, CGPoint(x: 17, y: 11.5), 1.1, ink)
        line(12, 14.5, 16, 14.5)
        line(14, 17, 14, 19)
        // Chassis, screen, articulated arms, clipboard and tracked wheel base.
        box(7, 19, 14, 10, radius: 2)
        box(10, 21, 8, 4)
        line(5, 21, 3, 23)
        line(3, 23, 3, 27)
        line(21, 21, 25, 23)
        box(23, 22, 6, 8)
        box(24.5, 21.5, 3, 2)
        line(25, 26, 27, 26)
        line(25, 28, 27, 28)
        box(6, 28, 16, 5, radius: 2)
        for x: CGFloat in [9, 14, 19] {
            Art.circle(ctx, CGPoint(x: x, y: 30.5), 1, ink)
        }
    }
}

enum BlueprintConduit {
    private static func spritePoint(_ p: CGPoint, floorHeight: CGFloat) -> CGPoint {
        CGPoint(x: p.x, y: floorHeight - p.y)
    }

    private static func distance(_ a: CGPoint, _ b: CGPoint) -> CGFloat { hypot(b.x - a.x, b.y - a.y) }

    private static func path(_ points: [CGPoint]) -> CGPath {
        let path = CGMutablePath()
        path.addLines(between: points)
        return path
    }

    /// Sample exact circular corner arcs so the trace and moving pulses share one centreline.
    private static func rounded(_ vertices: [CGPoint]) -> [CGPoint] {
        var points: [CGPoint] = []
        for vertex in vertices where points.last != vertex { points.append(vertex) }
        guard points.count > 2 else { return points }
        var result = [points[0]]
        for i in 1..<(points.count - 1) {
            let a = points[i - 1], b = points[i], c = points[i + 1]
            let ab = distance(a, b), bc = distance(b, c)
            let d1 = CGPoint(x: (a.x - b.x) / ab, y: (a.y - b.y) / ab)
            let d2 = CGPoint(x: (c.x - b.x) / bc, y: (c.y - b.y) / bc)
            guard abs(d1.x * d2.x + d1.y * d2.y) < 0.01 else {
                result.append(b)
                continue
            }
            let r = min(10, ab / 2, bc / 2)
            let start = CGPoint(x: b.x + d1.x * r, y: b.y + d1.y * r)
            let center = CGPoint(x: start.x + d2.x * r, y: start.y + d2.y * r)
            let angle = atan2(start.y - center.y, start.x - center.x)
            let sweep = (d1.x * d2.y - d1.y * d2.x > 0 ? -1.0 : 1.0) * CGFloat.pi / 2
            for step in 0...16 {
                let t = angle + sweep * CGFloat(step) / 16
                result.append(CGPoint(x: center.x + r * cos(t), y: center.y + r * sin(t)))
            }
        }
        result.append(points[points.count - 1])
        return result
    }

    private static func trace(_ path: CGPath, color: NSColor, width: CGFloat) -> SKShapeNode {
        let n = SKShapeNode(path: path)
        n.strokeColor = color
        n.lineWidth = width
        n.lineCap = .round
        n.lineJoin = .round
        return n
    }

    private static let pulseTextures: [SKTexture] = [BlueprintInk.teal, BlueprintInk.busy].map { color in
        Art.texture(CGSize(width: 14, height: 14)) { ctx in
            let center = CGPoint(x: 7, y: 7)
            Art.glow(ctx, center: center, radius: 7, Art.color(color, 0.7))
            Art.circle(ctx, center, 3.3, Art.color(color))
            Art.circle(ctx, center, 1.7, Art.color(BlueprintInk.pill))
        }
    }

    /// The live link to a desk: the bus's middle strand from the rack row into the room, then to the
    /// person's chair.
    static func makeNode(plan: FloorPlan, to ws: FloorPlan.Workstation, floorHeight: CGFloat, still: Bool) -> SKNode {
        let root = SKNode()
        let room = plan.office(ws.office)
        let side: FloorPlan.Side = room?.side ?? (ws.seat.x < plan.coreRack.midX ? .left : .right)
        guard var vertices = BlueprintArt.busRoute(plan, office: room, side: side, lane: 0), let last = vertices.last else { return root }
        let target = ws.seat
        vertices += [CGPoint(x: last.x, y: target.y), target]
        let points = rounded(vertices.map { spritePoint($0, floorHeight: floorHeight) })
        let length = Polyline.length(points)
        guard points.count > 1, length > 0 else { return root }

        let route = path(points)
        root.addChild(trace(route, color: Art.nsColor(BlueprintInk.teal, 0.28), width: 6))
        let mix = side == .left ? 0.20 : 0.74
        let color = NSColor(cgColor: Art.mix(BlueprintInk.teal, BlueprintInk.busy, mix))!
        let conductor = trace(route, color: color, width: 2.2)
        conductor.zPosition = 0.1  // even when the view ignores sibling order
        root.addChild(conductor)
        for endpoint in [points[0], points[points.count - 1]] {
            let pad = SKShapeNode(circleOfRadius: 3.5)
            pad.position = endpoint
            pad.lineWidth = 1.5
            pad.fillColor = Art.nsColor(BlueprintInk.vellum)
            pad.strokeColor = color
            pad.zPosition = 0.2
            root.addChild(pad)
        }

        // Start each pulse on a different fraction of the route, then repeat at constant speed.
        // Static mode keeps the same evenly spaced dots without scheduling any actions.
        let count = length > 220 ? 3 : 2
        let duration = TimeInterval(length / 76)
        for i in 0..<count {
            let fraction = (Double(i) + 0.5) / Double(count)
            let pulse = SKSpriteNode(texture: pulseTextures[i % pulseTextures.count], size: CGSize(width: 14, height: 14))
            pulse.position = Polyline.point(points, at: fraction).point
            pulse.zPosition = 0.3
            root.addChild(pulse)
            if !still {
                let rest = path(Polyline.rest(points, from: fraction))
                let first = SKAction.follow(rest, asOffset: false, orientToPath: false, duration: duration * (1 - fraction))
                let cycle = SKAction.follow(route, asOffset: false, orientToPath: false, duration: duration)
                pulse.run(.sequence([first, .repeatForever(cycle)]))
            }
        }
        return root
    }

    /// The dashed way a person has walked, along its own corners (floor points), with an arrow at
    /// the person's end, stopping short of the portrait.
    static func makeTrail(along route: [CGPoint], floorHeight: CGFloat) -> SKShapeNode {
        var pts = rounded(route.map { spritePoint($0, floorHeight: floorHeight) })
        guard pts.count > 1 else { return SKShapeNode() }
        // Stop 24 pt before the end so the arrow meets the portrait's edge.
        var cut: CGFloat = 24
        while pts.count > 1, cut > 0 {
            let a = pts[pts.count - 2], b = pts[pts.count - 1]
            let d = distance(a, b)
            if d > cut {
                pts[pts.count - 1] = CGPoint(x: b.x - (b.x - a.x) * cut / d, y: b.y - (b.y - a.y) * cut / d)
                cut = 0
            } else {
                pts.removeLast()
                cut -= d
            }
        }
        guard pts.count > 1 else { return SKShapeNode() }
        let ink = Art.nsColor(BlueprintInk.graphite, 0.55)
        let trail = trace(path(pts).copy(dashingWithPhase: 0, lengths: [3, 4]), color: ink, width: 1.2)
        let tip = pts[pts.count - 1], from = pts[pts.count - 2]
        let angle = atan2(tip.y - from.y, tip.x - from.x)
        let arrow = CGMutablePath()
        arrow.move(to: CGPoint(x: tip.x - 5 * cos(angle - .pi / 6), y: tip.y - 5 * sin(angle - .pi / 6)))
        arrow.addLine(to: tip)
        arrow.addLine(to: CGPoint(x: tip.x - 5 * cos(angle + .pi / 6), y: tip.y - 5 * sin(angle + .pi / 6)))
        trail.addChild(trace(arrow, color: ink, width: 1.2))
        return trail
    }

    static func makeTrail(from deskSeat: CGPoint, to current: CGPoint, floorHeight: CGFloat) -> SKShapeNode {
        let a = spritePoint(deskSeat, floorHeight: floorHeight), b = spritePoint(current, floorHeight: floorHeight)
        let length = distance(a, b)
        guard length > 18 else { return SKShapeNode() }
        let dx = (b.x - a.x) / length, dy = (b.y - a.y) / length
        let bow = min(28, length * 0.14)
        let control = CGPoint(x: (a.x + b.x) / 2 - dy * bow, y: (a.y + b.y) / 2 + dx * bow)
        // End the arrow at the edge of the portrait rather than behind it.
        let t: CGFloat = max(0.4, 1 - 24 / length)
        let u = 1 - t
        let tip = CGPoint(x: u * u * a.x + 2 * u * t * control.x + t * t * b.x,
                          y: u * u * a.y + 2 * u * t * control.y + t * t * b.y)
        let partialControl = CGPoint(x: a.x + t * (control.x - a.x), y: a.y + t * (control.y - a.y))
        let curve = CGMutablePath()
        curve.move(to: a)
        curve.addQuadCurve(to: tip, control: partialControl)
        let ink = Art.nsColor(BlueprintInk.graphite, 0.55)
        let trail = trace(curve.copy(dashingWithPhase: 0, lengths: [3, 4]), color: ink, width: 1.2)
        let angle = atan2(tip.y - partialControl.y, tip.x - partialControl.x)
        let arrow = CGMutablePath()
        arrow.move(to: CGPoint(x: tip.x - 5 * cos(angle - .pi / 6), y: tip.y - 5 * sin(angle - .pi / 6)))
        arrow.addLine(to: tip)
        arrow.addLine(to: CGPoint(x: tip.x - 5 * cos(angle + .pi / 6), y: tip.y - 5 * sin(angle + .pi / 6)))
        trail.addChild(trace(arrow, color: ink, width: 1.2))
        return trail
    }
}
