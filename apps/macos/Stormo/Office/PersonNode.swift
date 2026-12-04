import AppKit
import SpriteKit
import StormoKit

/// A person in the office: the same figure as the web office's (a 40×60 drawing shown at 1.15×),
/// seen from the front, back or side, with arms and legs as separate nodes that turn about the
/// shoulder and hip, so poses are SKActions.
final class PersonNode: SKNode {
    let agentID: String
    private let figure = SKNode()
    private var views: [String: FacingView] = [:]
    private var pose: Pose?
    private var facingKey = ""
    private var reduceMotion = false
    private let ring = SKShapeNode(ellipseOf: CGSize(width: 34, height: 10))

    /// Viewbox (x right, y down) → figure space (y up, origin at the person's anchor).
    static func local(_ x: CGFloat, _ y: CGFloat) -> CGPoint { CGPoint(x: x - 20, y: 33.04 - y) }

    init(agentID: String, sprite: ResolvedSprite) {
        self.agentID = agentID
        super.init()
        name = "agent:\(agentID)"
        ring.strokeColor = .clear
        ring.lineWidth = 2
        ring.position = CGPoint(x: 0, y: -27)
        ring.zPosition = -1
        addChild(ring)
        figure.setScale(1.15)
        addChild(figure)
        let art = FigureArt.textures(sprite)
        for key in ["front", "back", "side"] {
            let v = FacingView(key: key, art: art)
            v.root.isHidden = true
            figure.addChild(v.root)
            views[key] = v
        }
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }

    /// Squeeze the figure's own layering (limbs, shadow, ring) into `range` of z, so a floor that
    /// sorts people by depth (Studio) can sort the whole figure, not just its root. Call once, after
    /// init: the parts' z is set only there.
    func compressLayers(into range: CGFloat) {
        func walk(_ node: SKNode) {
            for child in node.children {
                child.zPosition *= range
                walk(child)
            }
        }
        walk(self)
    }

    /// The ring under the feet while selected.
    func setSelected(_ on: Bool, color: NSColor) {
        ring.strokeColor = on ? color : .clear
        ring.fillColor = on ? color.withAlphaComponent(0.18) : .clear
    }

    func apply(_ frame: PersonFrame, reduceMotion: Bool) {
        isHidden = frame.away
        let key: String
        switch frame.facing {
        case .down: key = "front"
        case .up: key = "back"
        case .left, .right: key = "side"
        }
        figure.xScale = frame.facing == .left ? -1.15 : 1.15
        let changed = key != facingKey || frame.pose != pose || reduceMotion != self.reduceMotion
        guard changed else { return }
        facingKey = key
        pose = frame.pose
        self.reduceMotion = reduceMotion
        for (k, v) in views { v.root.isHidden = k != key }
        views[key]?.pose(frame.pose, figure: figure, still: reduceMotion)
    }
}

/// One facing's parts and its poses.
private final class FacingView {
    let root = SKNode()
    let legL: SKSpriteNode, legR: SKSpriteNode
    let seatedLegs: SKSpriteNode?
    let body: SKSpriteNode
    let armL: SKSpriteNode?, armR: SKSpriteNode?, armS: SKSpriteNode?
    let cup: SKSpriteNode?
    let head: SKSpriteNode
    let shadow: SKSpriteNode
    let side: Bool

    init(key: String, art: FigureArt.Set) {
        side = key == "side"
        func full(_ t: SKTexture, z: CGFloat) -> SKSpriteNode {
            let n = SKSpriteNode(texture: t, size: CGSize(width: 40, height: 60))
            n.position = PersonNode.local(20, 30)
            n.zPosition = z
            return n
        }
        func pivoted(_ t: SKTexture, _ px: CGFloat, _ py: CGFloat, z: CGFloat) -> SKSpriteNode {
            let n = SKSpriteNode(texture: t, size: CGSize(width: 40, height: 60))
            n.anchorPoint = CGPoint(x: px / 40, y: 1 - py / 60)
            n.position = PersonNode.local(px, py)
            n.zPosition = z
            return n
        }
        shadow = full(art.shadow, z: 0)
        if side {
            legL = pivoted(art.sideLegL, 18, 41, z: 1)
            legR = pivoted(art.sideLegR, 20, 41, z: 1)
            seatedLegs = nil
            body = full(art.sideBody, z: 2)
            armS = pivoted(art.sideArm, 20, 26.5, z: 3)
            armL = nil
            armR = nil
            cup = nil
            head = full(art.sideHead, z: 4)
        } else {
            legL = pivoted(art.legL, 17, 41, z: 1)
            legR = pivoted(art.legR, 23, 41, z: 1)
            seatedLegs = full(art.seatedLegs, z: 1)
            body = full(key == "front" ? art.frontBody : art.backBody, z: 2)
            armL = pivoted(art.armL, 10.1, 26.5, z: 3)
            armR = pivoted(art.armR, 29.9, 26.5, z: 3)
            armS = nil
            cup = key == "front" ? full(art.cup, z: 3.5) : nil
            head = full(key == "front" ? art.frontHead : art.backHead, z: 4)
        }
        for n in [shadow, legL, legR, body, head] { root.addChild(n) }
        for n in [seatedLegs, armL, armR, armS, cup].compactMap({ $0 }) { root.addChild(n) }
    }

    private static func deg(_ d: CGFloat) -> CGFloat { -d * .pi / 180 }  // CSS clockwise → SpriteKit

    private func reset() {
        for n in [legL, legR, body, head, shadow, seatedLegs, armL, armR, armS, cup].compactMap({ $0 }) {
            n.removeAllActions()
            n.zRotation = 0
            n.yScale = 1
        }
        legL.position.y = PersonNode.local(0, 41).y
        legR.position.y = PersonNode.local(0, 41).y
        root.removeAllActions()
        root.position = .zero
        root.zRotation = 0
    }

    private func swing(_ node: SKNode?, from a: CGFloat, to b: CGFloat, period: TimeInterval, reversed: Bool = false, still: Bool) {
        guard let node else { return }
        let (x, y) = reversed ? (b, a) : (a, b)
        node.zRotation = Self.deg(x)
        guard !still else { return }
        let go = SKAction.rotate(toAngle: Self.deg(y), duration: period, shortestUnitArc: false)
        let back = SKAction.rotate(toAngle: Self.deg(x), duration: period, shortestUnitArc: false)
        go.timingMode = .easeInEaseOut
        back.timingMode = .easeInEaseOut
        node.run(.repeatForever(.sequence([go, back])))
    }

    func pose(_ pose: Pose, figure: SKNode, still: Bool) {
        reset()
        let seated = pose.seated || pose == .sofa
        legL.isHidden = seated
        legR.isHidden = seated
        shadow.isHidden = seated
        seatedLegs?.isHidden = pose != .sofa
        cup?.isHidden = pose != .coffee

        switch pose {
        case .sitIdle:
            armL?.zRotation = Self.deg(152)
            armR?.zRotation = Self.deg(-152)
            if !still {
                // Move the seated upper body as one piece so the shoulder pivots stay attached.
                let inhale = SKAction.moveTo(y: 0.5, duration: 1.7)
                let exhale = SKAction.moveTo(y: 0, duration: 1.7)
                inhale.timingMode = .easeInEaseOut
                exhale.timingMode = .easeInEaseOut
                root.run(.repeatForever(.sequence([inhale, exhale])))
            }
        case .sitType:
            swing(armL, from: 165, to: 172, period: 0.26, still: still)
            swing(armR, from: -165, to: -172, period: 0.26, reversed: true, still: still)
        case .sitRelax:
            root.zRotation = Self.deg(-7)
            root.position.y = -3
            armL?.zRotation = Self.deg(-148)
            armR?.zRotation = Self.deg(148)
        case .walk:
            if !still {
                root.run(.repeatForever(.sequence([.moveBy(x: 0, y: 1.5, duration: 0.26), .moveBy(x: 0, y: -1.5, duration: 0.26)])))
            }
            if side {
                swing(legL, from: -24, to: 24, period: 0.52, still: still)
                swing(legR, from: -24, to: 24, period: 0.52, reversed: true, still: still)
                swing(armS, from: -32, to: 32, period: 0.52, reversed: true, still: still)
            } else {
                if !still {
                    let lift = SKAction.group([.moveBy(x: 0, y: 2.5, duration: 0), .scaleY(to: 0.88, duration: 0)])
                    let drop = SKAction.group([.moveBy(x: 0, y: -2.5, duration: 0), .scaleY(to: 1, duration: 0)])
                    let step = SKAction.sequence([lift, .wait(forDuration: 0.26), drop, .wait(forDuration: 0.26)])
                    legL.run(.repeatForever(step))
                    legR.run(.sequence([.wait(forDuration: 0.26), .repeatForever(step)]))
                }
                swing(armL, from: -12, to: 12, period: 0.52, still: still)
                swing(armR, from: -12, to: 12, period: 0.52, reversed: true, still: still)
            }
        case .coffee:
            armR?.zRotation = 0
            if !still, let armR {
                let up = SKAction.rotate(toAngle: Self.deg(-150), duration: 0.56)
                let down = SKAction.rotate(toAngle: 0, duration: 0.7)
                armR.run(.repeatForever(.sequence([.wait(forDuration: 4.9), up, .wait(forDuration: 0.84), down])))
            }
        case .stretch:
            swing(armL, from: 150, to: 188, period: 2.4, still: still)
            swing(armR, from: -150, to: -188, period: 2.4, still: still)
        case .stand:
            armL?.zRotation = Self.deg(4)
            armR?.zRotation = Self.deg(-4)
        case .sofa:
            armL?.zRotation = Self.deg(-22)
            armR?.zRotation = Self.deg(22)
        }
    }
}

/// The figure's illustrated parts, shaded independently and cached per palette.
enum FigureArt {
    struct Set {
        var shadow, legL, legR, seatedLegs, frontBody, backBody, armL, armR, cup, frontHead, backHead: SKTexture
        var sideLegL, sideLegR, sideBody, sideArm, sideHead: SKTexture
    }

    nonisolated(unsafe) private static var cache: [String: Set] = [:]

    static func textures(_ s: ResolvedSprite) -> Set {
        let key = [s.skin, s.hair, s.hairStyle, s.shirt, s.pants, s.accessory].joined(separator: "|")
        if let hit = cache[key] { return hit }
        let made = make(s)
        cache[key] = made
        return made
    }

    private static func part(_ draw: @escaping (CGContext) -> Void) -> SKTexture {
        // 40×60 viewbox, drawn at the figure's 1.15× on top of the usual texture scale.
        let size = CGSize(width: 40 * 1.15, height: 60 * 1.15)
        return Art.texture(size) { ctx in
            ctx.scaleBy(x: 1.15, y: 1.15)
            draw(ctx)
        }
    }

    // Warm 10 o'clock light and a cooler occlusion tone, derived from the chosen palette.
    private struct Material {
        let base, light, shade: CGColor

        init(_ hex: String) {
            base = Art.color(hex)
            light = Art.mix(hex, "#fff8eb", 0.16)
            shade = Art.mix(hex, "#0b0c10", 0.28)
        }

        func gradient() -> CGGradient {
            CGGradient(colorsSpace: CGColorSpace(name: CGColorSpace.sRGB),
                       colors: [light, base, shade] as CFArray, locations: [0, 0.46, 1])!
        }
    }

    private struct Paint {
        let skin, hair, shirt, pants: Material
        let shoe = Material("#34363c")
        let hardware = Material("#343740")
        let porcelain = Material("#f3ede3")
        let gold = Material("#be8536")
        let eye = Material("#302829")
        let sole = Art.color("#15171b")
    }

    // Draw each part directly in viewbox coordinates. Clipping gives the gradients clean edges
    // even when separately animated limbs rotate out from the torso.
    private static func volume(_ c: CGContext, _ shape: CGPath, _ m: Material, round: Bool = false) {
        let r = shape.boundingBoxOfPath
        c.saveGState()
        c.addPath(shape)
        c.clip()
        let g = m.gradient()
        if round {
            c.translateBy(x: r.minX, y: r.minY)
            c.scaleBy(x: r.width, y: r.height)
            c.drawRadialGradient(g, startCenter: CGPoint(x: 0.28, y: 0.22), startRadius: 0,
                                 endCenter: CGPoint(x: 0.51, y: 0.53), endRadius: 0.64,
                                 options: [.drawsAfterEndLocation])
        } else {
            // A consistent diagonal across garments, with a little more light from the left.
            c.drawLinearGradient(g, start: CGPoint(x: r.minX, y: r.minY),
                                 end: CGPoint(x: r.maxX, y: r.maxY), options: [])
        }
        c.restoreGState()
    }

    private static func sculpt(_ c: CGContext, _ d: String, _ m: Material, round: Bool = false) {
        volume(c, SVGPath.parse(d), m, round: round)
    }

    private static func pill(_ c: CGContext, _ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat,
                             _ radius: CGFloat, _ m: Material) {
        let r = CGRect(x: x, y: y, width: w, height: h)
        volume(c, CGPath(roundedRect: r, cornerWidth: min(radius, w / 2),
                         cornerHeight: min(radius, h / 2), transform: nil), m)
    }

    private static func orb(_ c: CGContext, _ x: CGFloat, _ y: CGFloat, _ rx: CGFloat, _ ry: CGFloat,
                            _ m: Material) {
        volume(c, CGPath(ellipseIn: CGRect(x: x - rx, y: y - ry, width: rx * 2, height: ry * 2),
                         transform: nil), m, round: true)
    }

    private static func dot(_ c: CGContext, _ x: CGFloat, _ y: CGFloat, _ r: CGFloat, _ color: CGColor) {
        Art.circle(c, CGPoint(x: x, y: y), r, color)
    }

    private static func line(_ c: CGContext, _ d: String, _ color: CGColor, _ width: CGFloat = 0.65) {
        c.setStrokeColor(color)
        c.setLineWidth(width)
        c.setLineCap(.round)
        c.setLineJoin(.round)
        c.addPath(SVGPath.parse(d))
        c.strokePath()
    }

    private static func fill(_ c: CGContext, _ d: String, _ color: CGColor) {
        c.setFillColor(color)
        c.addPath(SVGPath.parse(d))
        c.fillPath()
    }

    // MARK: Head and hair

    private static func ear(_ c: CGContext, _ x: CGFloat, _ y: CGFloat, _ p: Paint) {
        orb(c, x, y, 1.5, 2.35, p.skin)
        dot(c, x, y + 0.15, 0.65, p.skin.shade.copy(alpha: 0.65)!)
    }

    private static func headShape(_ c: CGContext, view: String, _ p: Paint) {
        if view != "side" {
            ear(c, 10.9, 15.7, p)
            ear(c, 29.1, 15.7, p)
        }
        sculpt(c, "M11 13Q11 5 20 5Q29 5 29 13L28.6 17Q27.5 22.7 20 23Q12.5 22.7 11.4 17Z",
               p.skin, round: true)
        if view == "side" {
            orb(c, 28.6, 15.6, 1.4, 1.5, p.skin)
        }
        // Jaw/nape picks up the soft shadow cast towards the collar.
        line(c, "M17 21.7Q21 23 24.7 21", p.skin.shade.copy(alpha: 0.55)!, 0.75)
    }

    private static func curl(_ c: CGContext, _ x: CGFloat, _ y: CGFloat, _ r: CGFloat, _ h: Material) {
        orb(c, x, y, r, r, h)
        let d = "M\(x - r * 0.64) \(y - r * 0.12)Q\(x - r * 0.48) \(y - r * 0.67) \(x + r * 0.15) \(y - r * 0.66)"
        line(c, d, h.light.copy(alpha: 0.72)!, 0.58)
    }

    private static func hair(_ c: CGContext, style: String, view: String, _ p: Paint) {
        let h = p.hair
        let back = view == "back", side = view == "side"
        let sheen = h.light.copy(alpha: 0.86)!
        let strand = h.shade.copy(alpha: 0.72)!

        if style == "bald" {
            line(c, "M13.9 10.5Q15.1 7.8 18.4 7.6", Art.color("#fff8eb", 0.35), 0.75)
            return
        }

        if style == "curly" {
            if back {
                orb(c, 20, 13, 9, 9, h)
                for (x, y, r) in [(13.0, 16.0, 3.1), (26.7, 16, 3.1), (18, 19, 3.1),
                                  (23, 18.8, 3.2), (12, 10, 3.5), (27.8, 10, 3.4),
                                  (16, 12.6, 3.9), (23, 12.5, 4), (17, 6.5, 3.9), (23, 6.8, 3.7)] {
                    curl(c, x, y, r, h)
                }
            } else if side {
                sculpt(c, "M11 16Q10 8 16 5Q24 2 28 10Q21 8 19 14L18.4 18.4Q13 20 11 16Z", h, round: true)
                for (x, y, r) in [(12.5, 16.0, 3.2), (13, 10, 4), (18, 6, 4), (24, 6.5, 3.4)] {
                    curl(c, x, y, r, h)
                }
            } else {
                for (x, y, r) in [(11.5, 13.0, 2.6), (28.5, 13, 2.6), (13, 9, 3.6),
                                  (27, 9, 3.6), (17, 6, 3.8), (23, 6, 3.8), (20, 8.1, 3.4)] {
                    curl(c, x, y, r, h)
                }
            }
            return
        }

        let fade = style == "fade"
        let long = style == "long"
        let updo = style == "updo"

        // Long locks behind the crown, with sweeping ridges rather than a flat curtain.
        if long && back {
            sculpt(c, "M11 12Q20 8 29 12L29.5 29Q20 32 10.5 29Z", h)
            fill(c, "M25 15Q26 23 24.6 30.2L29.5 29L29 12Z", strand)
            line(c, "M13.2 15Q12.4 23 13.2 28.1M16 19Q15.6 25 16.3 29", sheen, 0.75)
            line(c, "M21 22Q22.5 26 21.2 29.6", strand)
        }

        if updo && !back {
            let x: CGFloat = side ? 12 : 20
            let y: CGFloat = side ? 8 : 3.6
            orb(c, x, y, 3.6, 3.6, h)
            line(c, "M\(x - 2.2) \(y - 0.6)Q\(x - 1.7) \(y - 2.5) \(x + 0.5) \(y - 2.6)", sheen)
        }

        if back {
            if fade {
                // A close-cropped transition between skin and the fuller crown.
                sculpt(c, "M11.4 12Q20 8 28.6 12L28.3 18Q25.9 21.7 20 21.8Q14.1 21.7 11.7 18Z", h)
                fill(c, "M11.8 18.1Q20 20.3 28.2 18.1L27 20Q20 23 13 20Z", p.skin.base.copy(alpha: 0.58)!)
                sculpt(c, "M11.4 12Q11.6 4.8 20 4.8Q28.4 4.8 28.6 12L27.7 16Q20 18.2 12.3 16Z", h, round: true)
                line(c, "M12.8 16.2Q20 18.1 27.4 16.2", strand)
            } else {
                sculpt(c, "M11 13Q10.2 4 20 4Q29.8 4 29 13Q29 19 25.3 21.2Q20 22.8 14.7 21.2Q11 19 11 13Z", h, round: true)
                fill(c, "M11.6 15.7Q14.2 20 20 20.2Q25.8 20 28.4 15.7Q27.9 20 25.3 21.2Q20 22.8 14.7 21.2Q12.1 20 11.6 15.7Z", strand)
                if !long && !updo {
                    orb(c, 20, 21.25, 3.55, 1.15, p.skin)
                }
            }
            line(c, "M13.3 10.5Q15.3 6 21.2 6.4", sheen, 0.95)
            line(c, "M12.9 13Q15.8 9.1 23.1 8.6", sheen.copy(alpha: 0.6)!)
            line(c, "M24.6 9.3Q27.3 13 25.6 17.7", strand)
            if updo {
                orb(c, 20, 6, 4.2, 4, h)
                line(c, "M16.8 6.5Q20 8.7 23.2 5.8", strand)
                line(c, "M17.2 4.8Q18.8 2.8 21.1 3.4", sheen, 0.75)
            }
        } else if side {
            if fade {
                sculpt(c, "M11.6 13Q11.5 5 20 5.2Q26.5 5.5 28 10Q22 8.8 19.4 10.4Q18 13.5 18.6 16.5Q13.6 17 11.6 13Z", h, round: true)
                fill(c, "M12 14Q15.2 15.8 18.6 14.5L18.6 16.5Q13.6 17 12 14Z", p.skin.base.copy(alpha: 0.45)!)
            } else if long {
                sculpt(c, "M11 15Q10 4 20 4.5Q27 5 28.6 10.5Q22 8.5 19.5 10.5Q18.5 16 19 27Q12 27 10.6 24Z", h)
                fill(c, "M16 15Q15.2 23 16.4 26.9L19 27Q18.5 16 19.5 10.5Z", strand)
                line(c, "M12.8 14Q12.1 21 13 24.5", sheen)
            } else {
                sculpt(c, "M11 15Q10 4 20 4.5Q27 5 28.6 10.5Q22 8.5 19 10.5Q17.5 14 18.4 18.4Q13 19 11 15Z", h, round: true)
                line(c, "M12 15Q14 17.4 17.3 17.5", strand)
            }
            line(c, "M13 10.1Q16 5.7 21.2 6.5", sheen, 0.9)
            line(c, "M12.8 12.3Q15.3 8.5 20.5 8.1", sheen.copy(alpha: 0.6)!)
        } else {
            if fade {
                sculpt(c, "M11.6 12Q12 5 20 5Q28 5 28.4 12Q25.5 8.6 20 9Q14.5 8.6 11.6 12Z", h, round: true)
                line(c, "M11.8 12Q15 8.7 20 9.1Q25 8.7 28.2 12", strand)
            } else if long {
                sculpt(c, "M10.6 14Q10 4 20 4Q30 4 29.4 14L30 25Q27.4 26 27 22.5L27 12Q20 9 13 12L13 22.5Q12.6 26 10 25Z", h)
                line(c, "M11.5 15L11.2 24", sheen)
                line(c, "M28.1 14L28.8 24", strand)
            } else {
                sculpt(c, "M11 13.5Q10.5 4 20 4Q29.5 4 29 13.5Q26.5 8.5 20 8.8Q13.5 8.5 11 13.5Z", h, round: true)
                line(c, "M11.4 12.5Q14.2 8.3 20 8.8Q25.8 8.3 28.6 12.5", strand)
            }
            line(c, "M13.1 9.3Q16 5.5 21.2 6.2", sheen, 0.85)
        }
    }

    private static func eye(_ c: CGContext, _ x: CGFloat, _ y: CGFloat, _ p: Paint) {
        orb(c, x, y, 1.05, 1.22, p.eye)
        dot(c, x - 0.25, y - 0.38, 0.32, Art.color("#fff8eb", 0.9))
    }

    // MARK: Accessories

    private static func accessory(_ c: CGContext, _ kind: String, view: String, _ p: Paint) {
        let side = view == "side", back = view == "back"
        switch kind {
        case "headset":
            let band = side ? "M13 8Q20 2.6 25 6" : "M10.8 13.5Q10.8 3.4 20 3.4Q29.2 3.4 29.2 13.5"
            line(c, band, p.sole, 1.9)
            line(c, band, p.hardware.light, 0.85)
            if side {
                orb(c, 18.6, 14.6, 2.75, 2.8, p.hardware)
                orb(c, 18.2, 14.4, 1.6, 1.85, p.hardware)
                line(c, "M18.6 16.9Q20 19.9 25.4 19.4", p.sole, 0.95)
                dot(c, 25.4, 19.4, 0.78, p.hardware.base)
            } else {
                pill(c, 8.8, 11.6, 3.3, 5.8, 1.4, p.hardware)
                pill(c, 27.9, 11.6, 3.3, 5.8, 1.4, p.hardware)
                line(c, "M9.7 12.7L9.7 15.1M28.8 12.7L28.8 15.1", p.hardware.light)
                if !back {
                    line(c, "M10.6 16.6Q12 20 16.4 19.6", p.sole, 0.95)
                    dot(c, 16.4, 19.6, 0.8, p.hardware.base)
                }
            }
        case "glasses":
            let frame = Art.color("#513b35")
            let glint = Art.color("#fff8eb", 0.63)
            func lens(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat) {
                let r = CGRect(x: x, y: y, width: w, height: 4.5)
                c.setStrokeColor(frame)
                c.setLineWidth(0.95)
                c.strokeEllipse(in: r)
                line(c, "M\(x + 0.9) \(y + 2)L\(x + 2) \(y + 0.9)", glint, 0.55)
            }
            if side {
                lens(22.8, 12.3, 4.4)
                line(c, "M22.8 14.2H19", frame, 0.95)
            } else if !back {
                lens(14.3, 12.7, 5)
                lens(20.7, 12.7, 5)
                line(c, "M19.3 14.9H20.7M11.8 14.3L14.3 14.8M25.7 14.8L28.2 14.3", frame, 0.9)
            } else {
                line(c, "M10.6 14.7L11.9 14.1M28.1 14.1L29.4 14.7", frame, 0.9)
            }
        case "cap":
            if side {
                sculpt(c, "M11 12Q11 4 20 4Q28 4.4 28.6 10Z", p.hardware, round: true)
                sculpt(c, "M23 9.6Q28 9 32 10.1Q32.5 11.7 30.4 11.9L24 11.6Z", p.hardware)
                line(c, "M24.6 11.5L30.6 11.6", p.sole)
                line(c, "M13.5 8.7Q16 5.6 20 5.7", p.hardware.light, 0.8)
            } else {
                sculpt(c, "M10.8 12Q11 3.6 20 3.6Q29 3.6 29.2 12Z", p.hardware, round: true)
                line(c, "M13.4 8.7Q15.2 5.5 20 5.2", p.hardware.light, 0.8)
                line(c, "M20 4.1Q24.8 6.3 25.5 11.5", p.hardware.shade)
                if back {
                    fill(c, "M11 11.5Q20 10.2 29 11.5L29 13Q20 11.9 11 13Z", p.hardware.shade)
                    pill(c, 17.5, 11.3, 5, 1.7, 0.6, p.hardware)
                } else {
                    pill(c, 13.7, 10.6, 12.6, 2.6, 1.2, p.hardware)
                    line(c, "M14.8 12.6Q20 13.2 25.2 12.6", p.sole, 0.85)
                }
            }
        case "earrings":
            for x: CGFloat in side ? [18.6] : [10.8, 29.2] {
                orb(c, x, side ? 18 : 17.5, 1.05, 1.2, p.gold)
                dot(c, x - 0.28, side ? 17.65 : 17.15, 0.35, Art.color("#fff0b2"))
            }
        default:
            break
        }
    }

    // MARK: Clothing and assembled textures

    private static func make(_ s: ResolvedSprite) -> Set {
        let p = Paint(skin: Material(s.skin), hair: Material(s.hair), shirt: Material(s.shirt), pants: Material(s.pants))
        let hairStyle = s.hairStyle

        func trouser(_ c: CGContext, x: CGFloat, width: CGFloat, height: CGFloat, shade: Bool = false) {
            pill(c, x, 40, width, height, 2, p.pants)
            line(c, "M\(x + 1.05) 42Q\(x + 1.8) \(40 + height * 0.6) \(x + 1.3) \(39 + height)", p.pants.light, 0.6)
            line(c, "M\(x + width - 0.8) 42.5L\(x + width - 1) \(39 + height)", p.pants.shade, 0.7)
            if shade {
                Art.fill(c, CGRect(x: x, y: 40, width: width, height: height),
                         p.pants.shade.copy(alpha: 0.22)!, radius: 2)
            }
        }
        func shoe(_ c: CGContext, x: CGFloat, y: CGFloat, width: CGFloat) {
            Art.fill(c, CGRect(x: x, y: y, width: width, height: 4), p.sole, radius: 1.8)
            pill(c, x + 0.1, y, width - 0.2, 3.2, 1.6, p.shoe)
            line(c, "M\(x + 1) \(y + 1)Q\(x + width * 0.4) \(y + 0.1) \(x + width - 1.1) \(y + 1.2)",
                 p.shoe.light, 0.58)
            line(c, "M\(x + 1.2) \(y + 3.15)L\(x + width - 1.2) \(y + 3.15)", Art.color("#b0a89c", 0.36), 0.5)
        }
        func leg(_ x: CGFloat, side: Bool = false, behind: Bool = false) -> SKTexture {
            part { c in
                trouser(c, x: x, width: side ? 5.5 : 5, height: 13, shade: behind)
                shoe(c, x: side ? x : x - 0.5, y: 51, width: side ? 8 : 6)
            }
        }
        func arm(_ x: CGFloat, hand: CGFloat) -> SKTexture {
            part { c in
                orb(c, hand, 39.4, 2.4, 2.4, p.skin)
                line(c, "M\(hand - 1) 40.4Q\(hand + 0.5) 41.2 \(hand + 1.3) 39.8",
                     p.skin.shade.copy(alpha: 0.6)!, 0.48)
                pill(c, x, 25, 5, 14, 2.5, p.shirt)
                line(c, "M\(x + 0.9) 28.2L\(x + 0.95) 35.8", p.shirt.light, 0.65)
                line(c, "M\(x + 0.7) 37.5Q\(x + 2.5) 38.2 \(x + 4.3) 37.5", p.shirt.shade, 0.75)
                line(c, "M\(x + 1.2) 38.4L\(x + 3.2) 38.4", p.shirt.light, 0.48)
            }
        }
        func torso(_ c: CGContext, view: String) {
            // Broad rounded shoulders, slightly tapered waist and a lower/right fold.
            pill(c, 17.5, 21, 5, 5, 1.1, p.skin)
            if view == "side" {
                sculpt(c, "M18 24Q14 24 13.2 29Q13 35 14 40Q14.4 43 18 43H23Q26 43 26.5 39L27 30Q27 24 22 24Z", p.shirt)
                line(c, "M15 28Q16 25.7 18.2 25.4", p.shirt.light, 0.85)
                line(c, "M14.5 40.9Q20 42 25.1 40.9", p.shirt.shade, 0.8)
                line(c, "M18 24.6Q20.5 26 22.5 24.6", p.shirt.shade, 0.9)
            } else {
                sculpt(c, "M17.2 24Q11.4 24 11 29.2L12 38.8Q12 42.8 16 43H24Q28 42.8 28 38.8L29 29.2Q28.6 24 22.8 24Z", p.shirt)
                fill(c, "M26.5 26.5Q29 27.1 28.8 30L28 38.8Q28 42.8 24 43H21.5Q26 41.7 26.2 38.4Z",
                     p.shirt.shade.copy(alpha: 0.5)!)
                line(c, "M12.6 29.2Q13.2 25.8 16.6 25.3", p.shirt.light, 0.9)
                line(c, "M13.8 40.9Q20 42.1 26.2 40.9", p.shirt.shade, 0.75)
                line(c, "M15.2 41.9Q19 42.5 23 41.9", p.shirt.light.copy(alpha: 0.65)!, 0.5)
                if view == "front" {
                    fill(c, "M16.6 24.2L20 27.9L23.4 24.2Z", p.skin.base)
                    line(c, "M16.5 24.3L20 28.3L23.5 24.3", p.shirt.shade, 1.15)
                    line(c, "M16.7 25.2L20 29L23.2 25.2", p.shirt.light, 0.6)
                } else {
                    line(c, "M16.3 24.7Q20 26.6 23.7 24.7", p.shirt.shade, 1.0)
                    line(c, "M17 25.6Q20 27 23 25.6", p.shirt.light, 0.65)
                    line(c, "M14 28.5Q16 29.4 18 29.4M22 29.4Q24 29.2 26 28.5",
                         p.shirt.shade.copy(alpha: 0.7)!, 0.6)
                }
            }
        }
        func head(_ view: String) -> SKTexture {
            part { c in
                headShape(c, view: view, p)
                hair(c, style: hairStyle, view: view, p)
                if view == "front" {
                    eye(c, 16.8, 15, p)
                    eye(c, 23.2, 15, p)
                    orb(c, 20, 16.9, 0.9, 0.75, p.skin)
                    dot(c, 14.5, 17.7, 0.75, Art.color("#dd826c", 0.23))
                    dot(c, 25.5, 17.7, 0.75, Art.color("#dd826c", 0.23))
                    line(c, "M18 18.9Q20 20.25 22 18.9", p.skin.shade, 0.95)
                    line(c, "M18.9 20.5Q20 20.8 21 20.5", p.skin.light, 0.5)
                } else if view == "side" {
                    ear(c, 18.6, 15.8, p)
                    eye(c, 25, 14.6, p)
                    line(c, "M26 19Q27 19.2 27.8 18.6", p.skin.shade, 0.8)
                }
                accessory(c, s.accessory, view: view, p)
            }
        }

        return Set(
            shadow: part { c in
                c.saveGState()
                c.translateBy(x: 20, y: 56.8)
                c.scaleBy(x: 13, y: 3.1)
                let dark = Art.color("#0b0c10", 0.48)
                let g = CGGradient(colorsSpace: CGColorSpace(name: CGColorSpace.sRGB),
                                   colors: [dark, dark.copy(alpha: 0.24)!, dark.copy(alpha: 0)!] as CFArray,
                                   locations: [0, 0.55, 1])!
                c.drawRadialGradient(g, startCenter: .zero, startRadius: 0, endCenter: .zero,
                                     endRadius: 1, options: [])
                c.restoreGState()
            },
            legL: leg(14.4), legR: leg(20.6),
            seatedLegs: part { c in
                trouser(c, x: 14.4, width: 5, height: 7)
                trouser(c, x: 20.6, width: 5, height: 7)
                shoe(c, x: 13.9, y: 45, width: 6)
                shoe(c, x: 20.1, y: 45, width: 6)
            },
            frontBody: part { c in torso(c, view: "front") },
            backBody: part { c in torso(c, view: "back") },
            armL: arm(7.6, hand: 10.1), armR: arm(27.4, hand: 29.9),
            cup: part { c in
                line(c, "M32.3 37.1Q35.1 36.8 34.8 39Q34.5 40.4 32.2 40.1", p.porcelain.shade, 0.95)
                line(c, "M32.6 37.3Q34.4 37 34.2 38.3", p.porcelain.light, 0.55)
                sculpt(c, "M27.6 36.9Q30.2 35.6 32.6 36.9L32.3 40.5Q30.2 42 27.9 40.5Z", p.porcelain)
                orb(c, 30.1, 36.8, 2.55, 1.15, p.porcelain)
                orb(c, 30.1, 36.85, 1.85, 0.68, Material("#513220"))
                line(c, "M28.2 36.5Q29.6 35.9 30.6 36.15", Art.color("#fff8eb"), 0.55)
                line(c, "M28.5 37.9L28.65 40", p.porcelain.light, 0.6)
            },
            frontHead: head("front"), backHead: head("back"),
            sideLegL: leg(15.5, side: true, behind: true),
            sideLegR: leg(17.5, side: true),
            sideBody: part { c in torso(c, view: "side") },
            sideArm: arm(17.5, hand: 20),
            sideHead: head("side"))
    }
}
