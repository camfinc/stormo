import AppKit
import SpriteKit
import StormoKit

// The office's live pieces: screens, the robot, name tags, bubbles, markers, rack lights, clocks.

/// A monitor's screen: dark when off shift, a screensaver when idle, its app gently breathing
/// while working, red-tinged on alert, blinking while booting.
final class ScreenNode: SKNode {
    private let app: String
    private let size: CGSize
    private let hue: String
    private let background = SKSpriteNode()
    private let content = SKSpriteNode()
    private let saver = SKSpriteNode()
    private let glow = SKSpriteNode()
    private var mode: OfficeMode?
    private var still = false

    init(app: String, size: CGSize, hue: String) {
        self.app = app
        self.size = size
        self.hue = hue
        super.init()
        glow.texture = ScreenArt.glow(size: size)
        glow.size = CGSize(width: size.width + 36, height: size.height + 36)
        glow.zPosition = -1
        glow.blendMode = .add
        background.size = size
        content.size = size
        content.texture = ScreenArt.content(app: app, size: size)
        saver.texture = ScreenArt.saver(hue: hue)
        saver.size = CGSize(width: 15, height: 15)
        for n in [glow, background, content, saver] { addChild(n) }
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }

    func set(_ mode: OfficeMode, still: Bool) {
        guard mode != self.mode || still != self.still else { return }
        self.mode = mode
        self.still = still
        for n in [background, content, saver, glow] { n.removeAllActions() }
        background.texture = nil
        background.color = Art.nsColor("#070b0f")
        background.colorBlendFactor = 1
        content.alpha = 0
        saver.isHidden = true
        glow.isHidden = true
        switch mode {
        case .away, .unknown, .down:
            break
        case .idle:
            glow.isHidden = false
            glow.color = Art.nsColor(hue)
            glow.colorBlendFactor = 1
            glow.alpha = 0.3
            saver.isHidden = false
            let pts = [(0.08, 0.18), (0.7, 0.6), (0.4, 0.1), (0.8, 0.3), (0.15, 0.62)].map {
                CGPoint(x: (CGFloat($0.0) - 0.5) * size.width + 4, y: (0.5 - CGFloat($0.1)) * size.height - 4)
            }
            saver.position = pts[0]
            if !still {
                // Drifts through the points and back, like the web office's screensaver.
                let there = pts.dropFirst().map { SKAction.move(to: $0, duration: 7.0 / 4) }
                let back = pts.reversed().dropFirst().map { SKAction.move(to: $0, duration: 7.0 / 4) }
                saver.run(.repeatForever(.sequence(there + back)))
            }
        case .busy, .alert:
            background.texture = ScreenArt.lit(hue: hue, size: size)
            background.colorBlendFactor = 0
            glow.isHidden = false
            glow.color = Art.nsColor(mode == .busy ? OfficePalette.busy : OfficePalette.bad)
            glow.colorBlendFactor = 1
            glow.alpha = mode == .busy ? 0.68 : 0.4
            content.alpha = mode == .busy ? 1 : 0.6
            if mode == .busy, !still {
                func breathe(_ node: SKNode, low: CGFloat, high: CGFloat) {
                    let dim = SKAction.fadeAlpha(to: low, duration: 1.4)
                    let brighten = SKAction.fadeAlpha(to: high, duration: 1.4)
                    dim.timingMode = .easeInEaseOut
                    brighten.timingMode = .easeInEaseOut
                    node.run(.repeatForever(.sequence([dim, brighten])))
                }
                breathe(content, low: 0.78, high: 1)
                breathe(glow, low: 0.48, high: 0.68)
            }
        case .arriving:
            if !still {
                background.run(.repeatForever(.sequence([
                    .colorize(with: Art.nsColor("#070b0f"), colorBlendFactor: 1, duration: 0), .wait(forDuration: 0.6),
                    .colorize(with: NSColor(cgColor: Art.mix("#070b0f", OfficePalette.warn, 0.2))!, colorBlendFactor: 1, duration: 0), .wait(forDuration: 0.6),
                ])))
            }
        }
    }
}

enum ScreenArt {
    nonisolated(unsafe) private static var cache: [String: SKTexture] = [:]

    private static func cached(_ key: String, _ make: () -> SKTexture) -> SKTexture {
        if let t = cache[key] { return t }
        let t = make()
        cache[key] = t
        return t
    }

    static func glow(size: CGSize) -> SKTexture {
        cached("glow-\(size.width)-\(size.height)") {
            let s = CGSize(width: size.width + 36, height: size.height + 36)
            return Art.texture(s) { ctx in
                let r = CGRect(x: 18, y: 18, width: size.width, height: size.height)
                ctx.setShadow(offset: .zero, blur: 17, color: Art.color("#ffffff", 0.7))
                Art.fill(ctx, r, .white, radius: 3)
                ctx.setShadow(offset: .zero, blur: 6, color: Art.color("#ffffff", 0.38))
                Art.fill(ctx, r, .white, radius: 3)
            }
        }
    }

    static func saver(hue: String) -> SKTexture {
        cached("saver-\(hue)") {
            Art.texture(CGSize(width: 15, height: 15)) { ctx in
                ctx.setShadow(offset: .zero, blur: 6, color: Art.color(hue))
                Art.fill(ctx, CGRect(x: 4, y: 4, width: 7, height: 7), Art.mix(hue, "#ffffff", 0.2), radius: 2)
            }
        }
    }

    static func lit(hue: String, size: CGSize) -> SKTexture {
        cached("lit-\(hue)-\(size.width)-\(size.height)") {
            Art.texture(size) { ctx in Art.vgradient(ctx, CGRect(origin: .zero, size: size), Art.mix("#070b0f", hue, 0.18), Art.color("#070b0f"), radius: 2) }
        }
    }

    /// The six apps share understated window chrome and a thin anti-reflective glass sheen.
    static func content(app: String, size: CGSize) -> SKTexture {
        cached("app-\(app)-\(size.width)-\(size.height)") {
            Art.texture(size) { ctx in
                // Lay out a miniature window on a common 52×28 canvas, then fit either monitor.
                ctx.scaleBy(x: size.width / 52, y: size.height / 28)
                let window = CGRect(x: 0, y: 0, width: 52, height: 28)
                ctx.addPath(CGPath(roundedRect: window, cornerWidth: 2, cornerHeight: 2, transform: nil))
                ctx.clip()
                @MainActor func bar(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat, _ c: String, r: CGFloat = 1) {
                    Art.fill(ctx, CGRect(x: x, y: y, width: w, height: h), Art.color(c), radius: r)
                }
                @MainActor func dot(_ x: CGFloat, _ y: CGFloat, _ c: String, radius: CGFloat = 0.85) {
                    Art.circle(ctx, CGPoint(x: x, y: y), radius, Art.color(c))
                }

                // The screen content is below the common title strip.
                switch app {
                case "code":
                    bar(0, 5.5, 9, 22.5, "#191f29", r: 0)
                    for i in 0..<5 {
                        let y = 8.5 + CGFloat(i) * 3.8
                        bar(2, y, 4, 1.1, i == 1 ? "#818cf8" : "#596170")
                    }
                    bar(10, 6.5, 0.5, 20, "#353947", r: 0)
                    for (i, row) in [(13.0, 19.0, "#c7d2fe"), (17, 10, "#d8a9c9"), (17, 23, "#a7d8bd"),
                                     (21, 12, "#86c8e2"), (17, 19, "#c7d2fe"), (13, 9, "#9da7bd")].enumerated() {
                        let y = 8 + CGFloat(i) * 3.15
                        bar(row.0, y, row.1, 1.35, row.2)
                        if i == 1 || i == 4 { bar(row.0 + row.1 + 2, y, 6, 1.35, "#8290a5") }
                    }
                    bar(41, 9, 7, 1, "#454c61")
                    bar(41, 11, 4, 1, "#454c61")
                case "records":
                    bar(3, 7.5, 17, 2.2, "#5ccabe")
                    bar(40, 7, 9, 3.5, "#314d4f")
                    bar(3, 12, 46, 3, "#303842")
                    for i in 0..<3 {
                        let y = 16 + CGFloat(i) * 3.8
                        bar(3, y, 46, 3.2, i % 2 == 0 ? "#202832" : "#28313a", r: 0.5)
                        dot(5.5, y + 1.6, i == 1 ? "#e9bd75" : "#5ccabe")
                        bar(9, y + 1, 14 - CGFloat(i) * 1.5, 1.2, "#b5c5d1")
                        bar(26, y + 1, 8, 1.2, "#78899c")
                        bar(38, y + 0.6, 8, 2, i == 1 ? "#867347" : "#386d60")
                    }
                case "design":
                    bar(0, 5.5, 7, 22.5, "#262835", r: 0)
                    for i in 0..<4 {
                        bar(2, 8 + CGFloat(i) * 4.4, 3, 2.8, i == 0 ? "#a5a1ff" : "#727989")
                    }
                    bar(10, 7.5, 28, 18, "#e7ded0", r: 1)
                    bar(12, 9.5, 24, 7, "#a1a1d3")
                    bar(14, 11.5, 10, 1.6, "#f4efe7")
                    bar(12, 18, 11, 5.5, "#5bb9ad")
                    bar(25, 18, 11, 5.5, "#d6ad78")
                    for (i, c) in ["#b0a6ed", "#67bdb2", "#dfb677", "#d49eb2"].enumerated() {
                        bar(41 + CGFloat(i % 2) * 4.5, 8 + CGFloat(i / 2) * 4.5, 3.6, 3.6, c)
                    }
                    for i in 0..<3 { bar(41, 18 + CGFloat(i) * 2.8, 7, 1.2, "#68758a") }
                case "charts":
                    bar(4, 7.5, 13, 2, "#c6cdd7")
                    bar(37, 7.5, 4, 1.6, "#5ccabe")
                    bar(43, 7.5, 5, 1.6, "#dcb576")
                    for y in [13.0, 19, 25] { bar(4, y, 44, 0.5, "#414653", r: 0) }
                    for (i, frac) in [0.34, 0.55, 0.43, 0.75, 0.63, 0.92].enumerated() {
                        let bh = 13 * frac
                        bar(6 + CGFloat(i) * 7.2, 25 - bh, 4.8, bh, i == 5 ? "#5ccabe" : "#dcb576", r: 0.8)
                    }
                case "inbox":
                    bar(0, 5.5, 52, 22.5, "#e9e5de", r: 0)
                    bar(0, 5.5, 6, 22.5, "#344557", r: 0)
                    bar(6, 5.5, 13, 22.5, "#faf7f0", r: 0)
                    for i in 0..<5 {
                        let y = 7 + CGFloat(i) * 4
                        if i == 1 { bar(6, y, 13, 3.8, "#d5e1e0", r: 0) }
                        dot(8.5, y + 1.8, "#6c9c94")
                        bar(11, y + 1.1, 6, 1.2, "#9b9fa7")
                    }
                    bar(21, 8, 12, 1.8, "#687b89")
                    bar(21, 12, 23, 4.5, "#c9d7df")
                    bar(30, 18, 18, 4.5, "#afcfca")
                    bar(21, 24, 29, 2.2, "#f9f6ef")
                default:  // chat
                    bar(0, 5.5, 9, 22.5, "#232b35", r: 0)
                    for i in 0..<4 {
                        let y = 9 + CGFloat(i) * 4.8
                        dot(4.5, y, i == 0 ? "#67c9be" : "#7f8da2", radius: 1.5)
                    }
                    for i in 0..<4 {
                        let y = 7.5 + CGFloat(i) * 4.1
                        let x: CGFloat = i % 2 == 0 ? 12 : 30
                        let w: CGFloat = i % 2 == 0 ? 23 : 19
                        bar(x, y, w, 3.5, i % 2 == 0 ? "#3c4b5e" : "#285b58", r: 1.5)
                        bar(x + 2, y + 1.4, w * 0.65, 0.7, i % 2 == 0 ? "#a8b9cb" : "#a0d9ce")
                    }
                    bar(12, 25, 37, 2, "#303a46")
                    dot(47, 26, "#5ccabe", radius: 0.65)
                }

                Art.vgradient(ctx, CGRect(x: 0, y: 0, width: 52, height: 5.5),
                              Art.color("#333541"), Art.color("#20242e"))
                for (i, c) in ["#b77e7b", "#c3ab76", "#78a99c"].enumerated() {
                    dot(3.3 + CGFloat(i) * 3.1, 2.7, c, radius: 0.9)
                }
                bar(22, 2, 9, 1.3, "#747d8b")
                bar(46, 2, 3, 1.3, "#596372")
                // A single diagonal band catches light without washing out the app.
                let glare = CGMutablePath()
                glare.move(to: CGPoint(x: 11, y: 0))
                glare.addLine(to: CGPoint(x: 29, y: 0))
                glare.addLine(to: CGPoint(x: 47, y: 28))
                glare.addLine(to: CGPoint(x: 29, y: 28))
                glare.closeSubpath()
                ctx.setFillColor(Art.color("#ffffff", 0.06))
                ctx.addPath(glare)
                ctx.fillPath()
            }
        }
    }
}

/// The core's sync robot (docs/core.md §3): rolls to a desk when that agent's nap lands.
final class RobotNode: SKNode {
    private let body = SKSpriteNode(texture: RobotArt.body, size: CGSize(width: 30, height: 34))
    private let note = SKSpriteNode()
    private let ring = SKShapeNode(ellipseOf: CGSize(width: 30, height: 9))
    private var leds: [SKShapeNode] = []
    private var ledStill: Bool?
    private var lastNote = ""
    private var state = ""
    /// The note grows against the camera like the floor's other labels.
    var noteScale: CGFloat = 1 { didSet { note.setScale(noteScale) } }

    override init() {
        super.init()
        name = "robot"
        ring.strokeColor = .clear
        ring.lineWidth = 2
        ring.position = CGPoint(x: 0, y: -5)
        ring.zPosition = -1
        addChild(ring)
        // The floor point is the robot's base: (15, 24) in its 30×34 drawing.
        body.anchorPoint = CGPoint(x: 0.5, y: 10.0 / 34)
        addChild(body)
        for (x, c) in [(12.4, "#34d399"), (15.0, "#2dd4bf"), (17.6, "#d3b57e")] {
            let led = SKShapeNode(circleOfRadius: 0.8)
            led.fillColor = Art.nsColor(c)
            led.strokeColor = .clear
            led.position = CGPoint(x: x - 15, y: 24 - 19.5)
            body.addChild(led)
            leds.append(led)
        }
        note.anchorPoint = CGPoint(x: 0.5, y: 0)
        note.position = CGPoint(x: 0, y: 28)
        note.isHidden = true
        addChild(note)
        isAccessibilityElement = true
        accessibilityRole = NSAccessibility.Role.button.rawValue
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }

    private var style: OfficeStyle = .classic

    func setStyle(_ style: OfficeStyle) {
        self.style = style
        body.texture = switch style {
        case .classic: RobotArt.body
        case .studio, .studio3D: StudioFurnitureArt.robotTexture
        case .blueprint: BlueprintLabelArt.robotTexture
        }
        if style == .studio {
            body.size = CGSize(width: 34, height: 42)
            body.anchorPoint = CGPoint(x: 0.5, y: 7.0 / 42)
            note.position = CGPoint(x: 0, y: 38)
            // In Studio the robot sorts at depth 4…12; the note stays under the tags (20).
            note.zPosition = 7
        } else {
            body.size = CGSize(width: 30, height: 34)
            body.anchorPoint = CGPoint(x: 0.5, y: 10.0 / 34)
            note.position = CGPoint(x: 0, y: 28)
            note.zPosition = 0
        }
        lastNote = ""
        ledStill = nil
        for led in leds {
            led.removeAllActions()
            led.isHidden = style != .classic
        }
    }

    func setSelected(_ on: Bool) {
        let color = Art.nsColor(style == .blueprint ? "#334c74" : "#2dd4bf")
        ring.strokeColor = on ? color : .clear
        ring.fillColor = on ? color.withAlphaComponent(0.18) : .clear
    }

    func apply(_ f: RobotFrame, note text: String, still: Bool) {
        body.xScale = f.facingLeft ? -1 : 1
        if style == .classic, still != ledStill {
            ledStill = still
            for (i, led) in leds.enumerated() {
                led.removeAllActions()
                led.alpha = 1
                if !still {
                    let dim = SKAction.fadeAlpha(to: 0.45, duration: 1.1)
                    let brighten = SKAction.fadeAlpha(to: 1, duration: 1.1)
                    dim.timingMode = .easeInEaseOut
                    brighten.timingMode = .easeInEaseOut
                    led.run(.sequence([.wait(forDuration: Double(i) * 0.7), .repeatForever(.sequence([dim, brighten]))]))
                }
            }
        }
        let s = "\(f.rolling)-\(f.writing)-\(still)"
        if s != state {
            state = s
            body.removeAction(forKey: "roll")
            body.position = .zero
            if f.rolling, !still {
                body.run(.repeatForever(.sequence([.moveBy(x: 0, y: 1, duration: 0.22), .moveBy(x: 0, y: -1, duration: 0.22)])), withKey: "roll")
            }
        }
        let show = f.writing && !text.isEmpty
        note.isHidden = !show
        if show, text != lastNote {
            lastNote = text
            let tex = style == .blueprint ? BlueprintLabelArt.bubble(text, thinking: false) : LabelArt.note(text)
            note.texture = tex
            note.size = tex.size().applying(CGAffineTransform(scaleX: 1 / Art.scale, y: 1 / Art.scale))
        }
        accessibilityLabel = f.writing ? "Sync robot: \(text)" : "Sync robot"
    }
}

enum RobotArt {
    static let body: SKTexture = Art.texture(CGSize(width: 30, height: 34)) { c in
        // Low ground contact and a metallic track assembly.
        c.setFillColor(Art.color("#000000", 0.35))
        c.fillEllipse(in: CGRect(x: 5, y: 29.4, width: 20, height: 4.4))
        let track = CGRect(x: 7, y: 24.8, width: 16, height: 6.8)
        Art.vgradient(c, track, Art.color("#78818b"), Art.color("#1d222a"), radius: 3.4)
        Art.stroke(c, track, Art.color("#171b21"), width: 0.65, radius: 3.4)
        for x in [10.5, 19.5] {
            let hub = CGPoint(x: x, y: 28.6)
            Art.circle(c, hub, 2.6, Art.color("#222933"))
            Art.circle(c, hub, 1.8, Art.color("#a0a5aa"))
            Art.circle(c, hub, 1.1, Art.color("#3e4651"))
            Art.circle(c, CGPoint(x: x - 0.4, y: 28.1), 0.4, Art.color("#d9d7ce"))
        }
        for x in [13.5, 15, 16.5] {
            Art.line(c, CGPoint(x: x, y: 29), CGPoint(x: x, y: 30.1), Art.color("#89929b", 0.65), width: 0.5)
        }

        // Porcelain torso with curved edges, a graphite chest inset and a warm top-left highlight.
        Art.vgradient(c, CGRect(x: 4.4, y: 15.5, width: 4.5, height: 8), Art.color("#9ea8a9"), Art.color("#444e59"), radius: 2.1)
        let torso = CGRect(x: 6, y: 13.5, width: 18, height: 13.2)
        Art.vgradient(c, torso, Art.color("#f4efe6"), Art.color("#818b92"), radius: 4.5)
        Art.stroke(c, torso, Art.color("#565d66"), width: 0.6, radius: 4.5)
        Art.line(c, CGPoint(x: 8, y: 16.8), CGPoint(x: 8, y: 22.4), Art.color("#fff8eb", 0.57), width: 0.8)
        Art.line(c, CGPoint(x: 10, y: 24.7), CGPoint(x: 20, y: 24.7), Art.color("#747f88"), width: 0.6)
        let bezel = CGRect(x: 9.5, y: 16.8, width: 11, height: 5.6)
        Art.vgradient(c, bezel, Art.color("#59636d"), Art.color("#d4d5ce"), radius: 1.8)
        Art.fill(c, bezel.insetBy(dx: 0.65, dy: 0.65), Art.color("#141a22"), radius: 1.2)
        Art.line(c, CGPoint(x: 11, y: 17.8), CGPoint(x: 19, y: 17.8), Art.color("#ffffff", 0.12), width: 0.45)

        // Dome and recessed glossy visor.
        Art.line(c, CGPoint(x: 15, y: 3.3), CGPoint(x: 15, y: 1.2), Art.color("#a9a49b"), width: 1.1)
        Art.circle(c, CGPoint(x: 15, y: 1.4), 1.35, Art.color("#b59969"))
        Art.circle(c, CGPoint(x: 14.8, y: 1.2), 0.8, Art.color("#2dd4bf"))
        let dome = CGRect(x: 6.5, y: 3, width: 17, height: 11.7)
        Art.vgradient(c, dome, Art.color("#fbf6ea"), Art.color("#88939b"), radius: 5)
        Art.stroke(c, dome, Art.color("#656c74"), width: 0.6, radius: 5)
        Art.line(c, CGPoint(x: 10.2, y: 4.1), CGPoint(x: 17, y: 4.1), Art.color("#ffffff", 0.7), width: 0.65)
        let visor = CGRect(x: 8.4, y: 5.1, width: 13.2, height: 7.7)
        Art.fill(c, visor, Art.color("#56616b"), radius: 3.3)
        Art.vgradient(c, visor.insetBy(dx: 0.6, dy: 0.6), Art.color("#242e3b"), Art.color("#0c0f16"), radius: 2.6)
        Art.line(c, CGPoint(x: 11, y: 6.1), CGPoint(x: 18.5, y: 6.1), Art.color("#ffffff", 0.15), width: 0.5)
        for x in [12.3, 17.7] {
            Art.glow(c, center: CGPoint(x: x, y: 9), radius: 2.4, Art.color("#2dd4bf", 0.4))
            Art.fill(c, CGRect(x: x - 1.1, y: 7.6, width: 2.2, height: 2.8), Art.color("#2dd4bf"), radius: 1.1)
            Art.circle(c, CGPoint(x: x - 0.2, y: 8.25), 0.45, Art.color("#c5fff2"))
        }

        // Oak clipboard, cream paper, a brass clip and the pen.
        let board = CGRect(x: 21, y: 15.2, width: 7.5, height: 10)
        Art.shadowed(c, blur: 1.5, offset: CGSize(width: 0.5, height: 0.7), alpha: 0.4) {
            Art.vgradient(c, board, Art.color("#b88b58"), Art.color("#77512d"), radius: 1.2)
        }
        Art.fill(c, CGRect(x: 22, y: 16.4, width: 5.4, height: 7.5), Art.color("#f4efe3"), radius: 0.5)
        Art.fill(c, CGRect(x: 23.2, y: 15.5, width: 3.2, height: 1.5), Art.color("#d3b57e"), radius: 0.5)
        for (y, w) in [(18.2, 3.5), (20.2, 3.5), (22.2, 2.1)] {
            Art.line(c, CGPoint(x: 22.9, y: y), CGPoint(x: 22.9 + w, y: y), Art.color("#6e6860"), width: 0.45)
        }
        Art.line(c, CGPoint(x: 26.6, y: 23.6), CGPoint(x: 29, y: 20.2), Art.color("#33495b"), width: 1.1)
        Art.circle(c, CGPoint(x: 26.6, y: 23.6), 0.35, Art.color("#bda779"))
    }
}

/// Text on the floor, drawn into textures (sharp at any zoom the camera allows).
protocol OfficeOverlayArt {
    static func marker(_ text: String, alert: Bool) -> SKTexture
    static func bubble(_ text: String, thinking: Bool) -> SKTexture
    static func rackSub(_ text: String, color: String, width: CGFloat) -> SKTexture
    static func blade(_ id: String, color: String, size: CGSize) -> SKTexture
    static func room(name: String, hue: String, summary: RoomSummary) -> SKTexture
}

enum LabelArt: OfficeOverlayArt {
    nonisolated(unsafe) private static var cache: [String: SKTexture] = [:]

    private static func cached(_ key: String, _ make: () -> SKTexture) -> SKTexture {
        if let t = cache[key] { return t }
        let t = make()
        if cache.count > 400 { cache.removeAll() }
        cache[key] = t
        return t
    }

    /// Architectural frosted-slate surface with a fine inner highlight along the top.
    private static func panel(_ ctx: CGContext, _ rect: CGRect, alpha: CGFloat = 0.92, radius: CGFloat,
                              border: CGColor = Art.color(OfficeTheme.wallBevel), fill: String = OfficeTheme.pillBg) {
        Art.fill(ctx, rect, Art.color(fill, alpha), radius: radius)
        Art.stroke(ctx, rect, border, width: 1, radius: radius)
        ctx.saveGState()
        ctx.clip(to: CGRect(x: rect.minX, y: rect.minY, width: rect.width, height: radius + 1))
        Art.stroke(ctx, rect.insetBy(dx: 1, dy: 1), Art.color("#fff8eb", 0.08), width: 0.5, radius: max(0, radius - 1))
        ctx.restoreGState()
    }

    /// The name tag under a person: portrait (or initials), name, what it is doing, ringed in its mode's colour.
    /// `stacked` puts the status under the name: narrower, so it can grow when the camera is far.
    /// `light` is the warm paper plate for a sunlit floor (Studio) instead of the dark slate.
    static func tag(name: String, status: String, ring: String, hue: String, avatar: NSImage?, stacked: Bool = false, light: Bool = false) -> SKTexture {
        cached("tag|\(name)|\(status)|\(ring)|\(hue)|\(avatar.map { ObjectIdentifier($0).hashValue } ?? 0)|\(stacked)|\(light)") {
            let ink = light ? "#2a211b" : OfficeTheme.ink
            let plate = light ? "#fbf6ec" : OfficeTheme.pillBg
            let nameText = Art.attributed(name, Art.font(11, weight: .bold), Art.nsColor(ink))
            let statusText = Art.attributed(status, Art.font(stacked ? 10 : 11, weight: .semibold), NSColor(cgColor: Art.mix(ring, ink, light ? 0.5 : 0.42))!)
            let ns = nameText.size(), ss = statusText.size()
            let statusW = min(ss.width, stacked ? 124 : 150)
            let size = stacked
                ? CGSize(width: max(18 + 5 + ns.width, statusW) + 14 + 4, height: 38 + 4)
                : CGSize(width: 18 + 5 + ns.width + 5 + statusW + 12 + 4, height: 24 + 4)
            return Art.texture(size) { ctx in
                let pill = CGRect(x: 2, y: 2, width: size.width - 4, height: size.height - 4)
                Art.shadowed(ctx, blur: 4, offset: CGSize(width: 0, height: 2), alpha: light ? 0.2 : 0.35) {
                    panel(ctx, pill, alpha: light ? 0.95 : 0.90, radius: stacked ? 9 : 12,
                          border: Art.mix(light ? "#c9b79c" : OfficeTheme.line, ring, light ? 0.35 : 0.42), fill: plate)
                }
                let mini = CGRect(x: pill.minX + 4, y: pill.minY + 3, width: 18, height: 18)
                ctx.saveGState()
                ctx.addEllipse(in: mini)
                ctx.clip()
                Art.fill(ctx, mini, Art.mix(plate, hue, 0.35))
                if let avatar {
                    avatar.draw(in: mini.insetBy(dx: -3, dy: -3).offsetBy(dx: 0, dy: 2), from: .zero, operation: .sourceOver, fraction: 1, respectFlipped: true, hints: nil)
                } else {
                    let initials = Art.attributed(String(name.split(separator: " ").compactMap(\.first).prefix(2)).uppercased(), Art.font(8, weight: .bold), Art.nsColor(ink))
                    let isz = initials.size()
                    Art.text(initials, at: CGPoint(x: mini.midX - isz.width / 2, y: mini.midY - isz.height / 2))
                }
                ctx.restoreGState()
                ctx.setStrokeColor(Art.color(ring))
                ctx.setLineWidth(1.6)
                ctx.strokeEllipse(in: mini.insetBy(dx: -0.4, dy: -0.4))
                Art.text(nameText, at: CGPoint(x: mini.maxX + 5, y: mini.midY - ns.height / 2))
                if stacked {
                    Art.text(statusText, at: CGPoint(x: pill.minX + 7, y: mini.maxY + 1), maxWidth: statusW)
                } else {
                    Art.text(statusText, at: CGPoint(x: mini.maxX + 5 + ns.width + 5, y: pill.midY - ss.height / 2), maxWidth: statusW)
                }
            }
        }
    }

    /// The speech bubble over someone working: where the work comes from.
    static func bubble(_ text: String, thinking: Bool) -> SKTexture {
        cached("bubble|\(text)|\(thinking)") {
            let t = Art.attributed("\(text)  ···", Art.font(10, weight: .bold), Art.nsColor("#17171b"))
            let s = t.size()
            let size = CGSize(width: s.width + 18, height: s.height + 13)
            return Art.texture(size) { ctx in
                let r = CGRect(x: 2, y: 1, width: size.width - 4, height: s.height + 6)
                let radius: CGFloat = 8
                let shape = CGMutablePath()
                shape.move(to: CGPoint(x: r.minX + radius, y: r.minY))
                shape.addLine(to: CGPoint(x: r.maxX - radius, y: r.minY))
                shape.addQuadCurve(to: CGPoint(x: r.maxX, y: r.minY + radius), control: CGPoint(x: r.maxX, y: r.minY))
                shape.addLine(to: CGPoint(x: r.maxX, y: r.maxY - radius))
                shape.addQuadCurve(to: CGPoint(x: r.maxX - radius, y: r.maxY), control: CGPoint(x: r.maxX, y: r.maxY))
                shape.addLine(to: CGPoint(x: r.minX + 15, y: r.maxY))
                shape.addLine(to: CGPoint(x: r.minX + 6, y: r.maxY + 3.5))
                shape.addQuadCurve(to: CGPoint(x: r.minX + 5, y: r.maxY + 2.5), control: CGPoint(x: r.minX + 4.5, y: r.maxY + 4))
                shape.addLine(to: CGPoint(x: r.minX + radius, y: r.maxY))
                shape.addQuadCurve(to: CGPoint(x: r.minX, y: r.maxY - radius), control: CGPoint(x: r.minX, y: r.maxY))
                shape.addLine(to: CGPoint(x: r.minX, y: r.minY + radius))
                shape.addQuadCurve(to: CGPoint(x: r.minX + radius, y: r.minY), control: CGPoint(x: r.minX, y: r.minY))
                shape.closeSubpath()
                Art.shadowed(ctx, blur: 3, offset: CGSize(width: 0, height: 2), alpha: 0.33) {
                    ctx.setFillColor(Art.color(thinking ? "#ede9fe" : "#f4f0e8"))
                    ctx.addPath(shape)
                    ctx.fillPath()
                }
                Art.text(t, at: CGPoint(x: 9, y: 4))
            }
        }
    }

    /// The gold count of learnings waiting for review, or the red "!".
    static func marker(_ text: String, alert: Bool) -> SKTexture {
        cached("marker|\(text)|\(alert)") {
            let accent = alert ? OfficePalette.bad : OfficePalette.gold
            let t = Art.attributed(text, Art.font(11, weight: .heavy, mono: true), NSColor(cgColor: Art.mix(accent, OfficeTheme.ink, 0.24))!)
            let s = t.size()
            let size = CGSize(width: max(20, s.width + 10) + 8, height: 28)
            return Art.texture(size) { ctx in
                let r = CGRect(x: 4, y: 4, width: size.width - 8, height: 20)
                ctx.saveGState()
                ctx.setShadow(offset: .zero, blur: 5, color: Art.color(accent, 0.36))
                Art.fill(ctx, r, Art.color(OfficeTheme.pillBg), radius: 10)
                ctx.restoreGState()
                panel(ctx, r, radius: 10, border: Art.mix(OfficeTheme.line, accent, 0.74))
                Art.text(t, at: CGPoint(x: r.midX - s.width / 2, y: r.midY - s.height / 2))
            }
        }
    }

    /// A room from far away: its name and its people by what they are doing.
    static func room(name: String, hue: String, summary s: RoomSummary) -> SKTexture {
        room(name: name, hue: hue, summary: s, light: false)
    }

    /// `light`: the warm paper plate of a sunlit floor (Studio), like its name tags.
    static func room(name: String, hue: String, summary s: RoomSummary, light: Bool) -> SKTexture {
        cached("room|\(name)|\(hue)|\(s.working)|\(s.idle)|\(s.attention)|\(s.offShift)|\(s.toReview)|\(light)") {
            let ink = light ? "#2a211b" : OfficeTheme.ink
            let title = Art.attributed(name.uppercased(), Art.font(13, weight: .heavy, mono: true), Art.nsColor(ink), kern: 1.2)
            let counts: [(Int, String)] = [(s.working, OfficePalette.busy), (s.idle, OfficePalette.ok), (s.attention, OfficePalette.bad),
                                           (s.offShift, OfficePalette.off), (s.toReview, OfficePalette.gold)].filter { $0.0 > 0 }
            let numbers = counts.map { Art.attributed("\($0.0)", Art.font(15, weight: .heavy, mono: true), Art.nsColor(ink)) }
            let empty = Art.attributed("nobody here", Art.font(11, weight: .semibold), Art.nsColor(light ? "#6b5d50" : OfficeTheme.ink2))
            let row = counts.isEmpty ? empty.size().width : numbers.reduce(CGFloat(0)) { $0 + 13 + $1.size().width } + 12 * CGFloat(counts.count - 1)
            let ts = title.size()
            let size = CGSize(width: max(ts.width, row) + 32 + 4, height: 62 + 4)
            return Art.texture(size) { ctx in
                let panel = CGRect(x: 2, y: 2, width: size.width - 4, height: 62)
                Art.shadowed(ctx, blur: 6, offset: CGSize(width: 0, height: 3), alpha: light ? 0.25 : 0.45) {
                    Art.fill(ctx, panel, Art.color(light ? "#fbf6ec" : OfficeTheme.pillBg, light ? 0.96 : 0.92), radius: 10)
                }
                Art.stroke(ctx, panel, Art.color(light ? "#c9b79c" : OfficeTheme.wallBevel), width: 1, radius: 10)
                let barWidth = min(36, panel.width - 20)
                Art.fill(ctx, CGRect(x: panel.midX - barWidth / 2, y: panel.minY + 4, width: barWidth, height: 1.5), Art.color(hue, 0.72), radius: 0.75)
                Art.text(title, at: CGPoint(x: panel.midX - ts.width / 2, y: panel.minY + 10))
                var x = panel.midX - row / 2
                let y = panel.minY + 33
                if counts.isEmpty { Art.text(empty, at: CGPoint(x: x, y: y + 2)) }
                for (i, (_, color)) in counts.enumerated() {
                    let n = numbers[i], ns = n.size()
                    ctx.saveGState()
                    ctx.setShadow(offset: .zero, blur: 5, color: Art.color(color))
                    Art.circle(ctx, CGPoint(x: x + 4, y: y + ns.height / 2), 4, Art.color(color))
                    ctx.restoreGState()
                    Art.text(n, at: CGPoint(x: x + 13, y: y))
                    x += 13 + ns.width + 12
                }
            }
        }
    }

    static func sticky() -> SKTexture {
        cached("sticky") {
            let t = Art.attributed("OFF SHIFT", Art.font(9, weight: .bold, mono: true), Art.nsColor(OfficeTheme.ink2), kern: 0.5)
            let s = t.size()
            let size = CGSize(width: s.width + 12, height: s.height + 6)
            return Art.texture(size) { ctx in
                let r = CGRect(x: 1, y: 1, width: size.width - 2, height: size.height - 3)
                Art.shadowed(ctx, blur: 2, offset: CGSize(width: 0, height: 1), alpha: 0.35) {
                    panel(ctx, r, radius: 3)
                }
                Art.text(t, at: CGPoint(x: (size.width - s.width) / 2, y: r.midY - s.height / 2))
            }
        }
    }

    static func note(_ text: String) -> SKTexture {
        cached("note|\(text)") {
            let t = Art.attributed(text, Art.font(10.5, weight: .semibold), Art.nsColor(OfficeTheme.ink))
            let s = t.size()
            let size = CGSize(width: s.width + 16, height: s.height + 8)
            return Art.texture(size) { ctx in
                panel(ctx, CGRect(origin: .zero, size: size), radius: 6)
                Art.text(t, at: CGPoint(x: 8, y: 4))
            }
        }
    }

    /// A blade in the fleet rack: the agent's id and a light in its mode's colour.
    static func blade(_ id: String, color: String, size: CGSize) -> SKTexture {
        cached("blade|\(id)|\(color)|\(size.width)|\(size.height)") {
            Art.texture(size) { ctx in
                let r = CGRect(origin: .zero, size: size)
                panel(ctx, r, radius: 2)
                ctx.saveGState()
                ctx.setShadow(offset: .zero, blur: 6, color: Art.color(color))
                Art.circle(ctx, CGPoint(x: 6.5, y: size.height / 2), 2.5, Art.color(color))
                ctx.restoreGState()
                Art.text(Art.attributed(id.uppercased(), Art.font(8, weight: .semibold, mono: true), Art.nsColor(OfficeTheme.ink2)),
                         at: CGPoint(x: 13, y: size.height / 2 - 5.5), maxWidth: size.width - 15)
            }
        }
    }

    /// The core rack's status line ("Using ChatGPT plan").
    static func rackSub(_ text: String, color: String, width: CGFloat) -> SKTexture {
        cached("sub|\(text)|\(color)|\(width)") {
            let t = Art.attributed(text, Art.font(9.5, weight: .medium, mono: true), Art.nsColor(OfficeTheme.ink2))
            let s = t.size()
            return Art.texture(CGSize(width: width, height: s.height + 2)) { ctx in
                // The scene supplies an extra 20pt of sprite width; keep the pill inside the cabinet.
                let textWidth = max(0, min(s.width, width - 30 - 14))
                let pillWidth = textWidth + 14
                let x = (width - pillWidth) / 2
                Art.fill(ctx, CGRect(x: x, y: 0, width: pillWidth, height: s.height + 2), Art.color(OfficeTheme.pillBg, 0.9), radius: 4)
                Art.circle(ctx, CGPoint(x: x + 5, y: s.height / 2 + 1), 1.8, Art.color(color))
                Art.text(t, at: CGPoint(x: x + 10, y: 1), maxWidth: textWidth)
            }
        }
    }

    /// A world clock: local time on a ceramic (day) or obsidian (night) analog dial.
    /// Keep the digital colon steady even when the scene alternates the two clock frames.
    static func clock(city: String, time: String, night: Bool, colon: Bool, size: CGSize, studio: Bool = false) -> SKTexture {
        cached("clock|\(studio)|\(city)|\(time)|\(night)|\(size.width)|\(size.height)") {
            Art.texture(size) { ctx in
                let module = CGRect(origin: .zero, size: size)
                if !studio {
                    panel(ctx, module, alpha: 1, radius: 5)
                }
                let diameter = studio ? min(size.height - 4, 24) : min(size.height - 8, 20)
                let radius = diameter / 2
                let center = CGPoint(x: (studio ? 3 : 4) + radius, y: size.height / 2)
                if studio {
                    // The plaster itself is the backing for the dial and its two labels.
                    Art.shadowed(ctx, blur: 2, offset: CGSize(width: 0.5, height: 1), alpha: 0.23) {
                        Art.circle(ctx, center, radius, Art.color("#fbf8f1"))
                    }
                } else {
                    Art.circle(ctx, center, radius, Art.color(night ? "#151821" : "#f3efe6"))
                }
                let rim = CGRect(x: center.x - radius + 0.5, y: center.y - radius + 0.5,
                                 width: diameter - 1, height: diameter - 1)
                ctx.setStrokeColor(studio ? Art.color("#3a3028") : Art.color(night ? "#6366f1" : "#454852", night ? 0.55 : 0.95))
                ctx.setLineWidth(studio ? 1.3 : 1)
                ctx.strokeEllipse(in: rim)
                func point(_ angle: CGFloat, _ length: CGFloat) -> CGPoint {
                    CGPoint(x: center.x + cos(angle) * length, y: center.y + sin(angle) * length)
                }
                let tickColor = studio ? Art.color("#4d4137") : Art.color(night ? "#a3a9b9" : "#454852", night ? 0.64 : 0.55)
                for i in 0..<12 {
                    let angle = CGFloat(i) / 12 * 2 * .pi - .pi / 2
                    let major = i % 3 == 0
                    Art.line(ctx, point(angle, radius - (major ? 3 : 2.4)), point(angle, radius - 1.7),
                             tickColor, width: major ? 0.65 : 0.45)
                }

                let parts = time.split(separator: ":")
                if parts.count == 2, let hr = Int(parts[0]), let min = Int(parts[1]),
                   (0..<24).contains(hr), (0..<60).contains(min) {
                    let minuteAngle = CGFloat(min) / 60 * 2 * .pi - .pi / 2
                    let hourAngle = (CGFloat(hr % 12) + CGFloat(min) / 60) / 12 * 2 * .pi - .pi / 2
                    let handColor = Art.color(studio ? "#3a3028" : (night ? "#e7eaf4" : "#2c2d35"))
                    Art.line(ctx, center, point(hourAngle, radius * 0.47), handColor, width: 1.35)
                    Art.line(ctx, center, point(minuteAngle, radius * 0.74), handColor, width: 0.85)
                    Art.circle(ctx, center, 1, Art.color(studio ? "#b7894a" : (night ? "#2dd4bf" : "#ad8854")))
                }

                let label = Art.attributed(city.uppercased(), Art.font(studio ? 7.5 : 6.5, weight: .bold, mono: true),
                                           Art.nsColor(studio ? "#3c3229" : OfficeTheme.ink2), kern: studio ? 0 : 0.7)
                let readout = Art.attributed(time, Art.font(studio ? 8.5 : 10, weight: studio ? .medium : .bold, mono: true),
                                             Art.nsColor(studio ? "#5e4f41" : OfficeTheme.ink))
                let left = center.x + radius + (studio ? 4 : 3)
                let width = max(0, size.width - left - 3)
                // Narrow modules can be only 56pt wide. Fit both lines rather than ellipsizing
                // the city or losing a minute digit; the standard fonts remain tabular.
                @MainActor func fitted(_ text: NSAttributedString, y: CGFloat) {
                    let measured = text.size()
                    guard width > 0, measured.width > 0 else { return }
                    ctx.saveGState()
                    ctx.translateBy(x: left, y: y)
                    ctx.scaleBy(x: min(1, width / measured.width), y: 1)
                    Art.text(text, at: .zero)
                    ctx.restoreGState()
                }
                let totalHeight = label.size().height + readout.size().height + 0.5
                let top = (size.height - totalHeight) / 2
                fitted(label, y: top)
                fitted(readout, y: top + label.size().height + 0.5)
            }
        }
    }
}
