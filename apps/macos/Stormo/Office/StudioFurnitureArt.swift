import AppKit
import SpriteKit
import StormoKit

enum StudioFurnitureArt {
    // All motifs use y-down coordinates. Local transforms keep small fittings reusable
    // on a desk, a side table, or a shelf without changing their proportions.
    private struct Surface {
        let ctx: CGContext
        func local(_ x: CGFloat, _ y: CGFloat, scale: CGFloat = 1, angle: CGFloat = 0, _ draw: () -> Void) {
            ctx.saveGState()
            ctx.translateBy(x: x, y: y)
            ctx.scaleBy(x: scale, y: scale)
            ctx.rotate(by: angle)
            draw()
            ctx.restoreGState()
        }
        func slab(
            _ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat, _ top: String, _ front: String,
            _ edge: CGFloat = 2, _ radius: CGFloat = 2
        ) {
            let body = CGRect(x: x, y: y, width: w, height: h)
            let face = CGRect(x: x, y: y, width: w, height: max(1, h - edge))
            shadow(blur: min(3, h / 6), drop: min(2.5, h / 6)) {
                Art.fill(ctx, body, Art.color(front), radius: radius)
            }
            Art.vgradient(ctx, face, Art.color(top), Art.mix(top, front, 0.24), radius: radius)
            line(x + radius, y + 1, x + w - radius, y + 1, "#fff7e642", 0.8)
            Art.stroke(ctx, body, Art.color(ink), width: min(1, w / 5, h / 5), radius: radius)
        }
        func shadow(blur: CGFloat, drop: CGFloat, _ draw: () -> Void) {
            ctx.saveGState()
            ctx.setShadow(offset: CGSize(width: drop * 0.32, height: -drop), blur: blur, color: Art.color("#26180c", 0.30))
            draw()
            ctx.restoreGState()
        }
        func fill(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat, _ color: String, _ radius: CGFloat = 0) {
            Art.fill(ctx, CGRect(x: x, y: y, width: w, height: h), Art.color(color), radius: radius)
        }
        func oval(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat, _ color: String) {
            ctx.setFillColor(Art.color(color))
            let rect = CGRect(x: x, y: y, width: w, height: h)
            ctx.fillEllipse(in: rect)
            if min(w, h) >= 3 {
                ctx.setStrokeColor(Art.color(ink, 0.78))
                ctx.setLineWidth(min(0.95, min(w, h) / 7))
                ctx.strokeEllipse(in: rect)
            }
        }
        func line(_ x: CGFloat, _ y: CGFloat, _ endX: CGFloat, _ endY: CGFloat, _ color: String, _ width: CGFloat = 1) {
            Art.line(ctx, CGPoint(x: x, y: y), CGPoint(x: endX, y: endY), Art.color(color), width: width)
        }
        func polygon(_ points: [(CGFloat, CGFloat)], _ color: String, outlined: Bool = true) {
            guard let first = points.first else { return }
            ctx.beginPath()
            ctx.move(to: CGPoint(x: first.0, y: first.1))
            for (x, y) in points.dropFirst() { ctx.addLine(to: CGPoint(x: x, y: y)) }
            ctx.closePath()
            ctx.setFillColor(Art.color(color))
            ctx.setStrokeColor(Art.color(ink, 0.85))
            ctx.setLineWidth(0.8)
            ctx.setLineJoin(.round)
            ctx.drawPath(using: outlined ? .fillStroke : .fill)
        }
        func curve(_ start: CGPoint, _ control: CGPoint, _ end: CGPoint, _ color: String, _ width: CGFloat) {
            ctx.beginPath()
            ctx.move(to: start)
            ctx.addQuadCurve(to: end, control: control)
            ctx.setStrokeColor(Art.color(color))
            ctx.setLineWidth(width)
            ctx.strokePath()
        }
        func stitch(_ rect: CGRect, _ color: String) {
            ctx.saveGState()
            ctx.setLineDash(phase: 0, lengths: [2, 1.6])
            Art.stroke(ctx, rect.insetBy(dx: 2, dy: 2), Art.color(color), width: 0.6, radius: 3)
            ctx.restoreGState()
        }
    }

    static func workstation(_ ctx: CGContext, _ ws: FloorPlan.Workstation, agent: FleetAgent?, look: OfficeLook) {
        let s = Surface(ctx: ctx)
        let origin = ws.rect.origin
        s.local(origin.x + 4, origin.y) {
            ctx.saveGState()
            if agent == nil {
                ctx.setAlpha(0.68)
                ctx.beginTransparencyLayer(in: CGRect(x: -10, y: -8, width: 168, height: 102), auxiliaryInfo: nil)
            }
            table(s, CGRect(x: 0, y: 26, width: 148, height: 32), legHeight: 22, apron: 6)
            s.line(74, 59, 74, 63, "#71502f")
            for x: CGFloat in [36, 108] { s.line(x, 61, x + 6, 61, brass, 1.3) }
            s.fill(37, 38, 74, 17, "#363330", 3)
            s.stitch(CGRect(x: 37, y: 38, width: 74, height: 17), "#8f8276")
            if let agent {
                let desk = look.desk(for: agent)
                for monitor in OfficeGeometry.monitors(ws, count: desk.apps.count) {
                    let r = monitor.rect
                    s.local(r.midX - ws.rect.minX - 4, r.midY - ws.rect.minY, angle: monitor.angle) {
                        let bottom = r.height / 2
                        s.slab(-8, bottom + 4, 16, 3, "#737778", "#30363b", 1)
                        s.line(0, bottom + 5, 0, bottom - 2, "#a1a39d", 3)
                        s.slab(-r.width / 2, -bottom, r.width, r.height, "#b3aea3", "#5a5854", 2, 3)
                        s.fill(-r.width / 2 + 3, -bottom + 3, r.width - 6, r.height - 6, "#14161a", 1)
                    }
                }
                s.slab(57, 44, 34, 9, "#565957", "#282b2c", 1.6, 2)
                for row in 0..<3 {
                    for col in 0..<10 {
                        s.fill(59 + CGFloat(col) * 3, 45 + CGFloat(row) * 1.8, 2.4, 1.3, "#303335", 0.25)
                    }
                }
                s.slab(96, 43, 6, 10, "#9d9f9b", "#595c5c", 2, 3)
                s.line(99, 45, 99, 47, "#4e5053")
                let spread: CGFloat = desk.apps.count < 2 ? 36 : 52
                for x in [74 - spread, 74 + spread] {
                    s.slab(x - 3, 31, 6, 9, "#5d5a52", ink, 2, 1)
                    s.oval(x - 1.8, 34, 3.6, 3.6, "#302e2a")
                }
                s.local(12, 32) { drawProp(s, "lamp", hue: brass) }
                let slots: [(CGFloat, CGFloat)] = [(17, 47), (128, 45), (137, 32), (31, 48)]
                let props = desk.props.filter { $0 != "lamp" }
                let basics = ["mug", "notebook", "pen-cup", "folders"].filter { !props.contains($0) }
                for (name, slot) in zip(props + basics, slots) {
                    s.local(slot.0, slot.1, scale: 0.72, angle: -0.08) {
                        prop(s, name, hue: look.hue(unit: ws.unit))
                    }
                }
            } else {
                s.local(118, 44, angle: 0.12) { drawProp(s, "notebook", hue: brass) }
                s.slab(58, 35, 32, 18, "#969b9a", "#595f61", 2, 2)
                s.line(61, 50, 87, 50, "#d3d4c9", 0.7)
            }
            if agent == nil { ctx.endTransparencyLayer() }
            ctx.restoreGState()
        }
        if let agent {
            side(s, look.desk(for: agent).side, ws: ws.rect, hue: look.hue(unit: ws.unit))
        }
    }

    private static let paper = "#f6ecd7", brass = "#c29c5e", walnut = "#69442e", ink = "#2a1e16"

    private static func prop(_ s: Surface, _ name: String, hue: String) {
        s.shadow(blur: 1.4, drop: 1.5) {
            s.ctx.beginTransparencyLayer(in: CGRect(x: -18, y: -17, width: 36, height: 36), auxiliaryInfo: nil)
            drawProp(s, name, hue: hue)
            s.ctx.endTransparencyLayer()
        }
    }

    private static func drawProp(_ s: Surface, _ name: String, hue: String) {
        switch name {
        case "folders":
            for (i, color) in ["#708986", "#bc8d55", "#beab79"].enumerated() {
                let y = CGFloat(i * 3 - 7)
                s.fill(-8, y, 7, 4, color, 1)
                s.slab(-9, y + 2, 18, 8, color, walnut, 1, 1)
            }
        case "ticket":
            s.local(-9, -3, angle: -0.12) {
                s.slab(0, 0, 19, 9, paper, "#afa185", 1, 1)
                s.fill(1, 1, 3, 6, hue)
                for y in [1, 3, 5] { s.line(13, CGFloat(y), 13, CGFloat(y + 1), walnut, 0.6) }
                s.line(6, 3, 11, 3, ink)
            }
        case "id-card":
            s.slab(-5, -6, 11, 14, "#c8d6cf", "#647674", 1)
            s.fill(-2, -8, 4, 4, brass, 1)
            s.oval(-2, -3, 4, 4, "#7b695d")
            s.oval(-3, 1, 6, 3, "#576d79")
            s.line(-3, 5, 3, 5, hue)
        case "headset":
            s.curve(.init(x: -7, y: 3), .init(x: 0, y: -16), .init(x: 7, y: 3), "#a7aaa4", 2.8)
            for x: CGFloat in [-9, 5] { s.slab(x, 0, 5, 8, "#53565a", ink, 2) }
            s.line(7, 5, 2, 8, "#a1a5a1")
        case "phone":
            s.slab(-8, -6, 16, 13, "#515959", ink)
            s.slab(-9, -7, 18, 5, ink, "#15191c")
            for x: CGFloat in [-3, 0, 3] { for y: CGFloat in [0, 3] { s.oval(x, y, 1.3, 1.3, paper) } }
        case "globe":
            s.oval(-6, 5, 12, 4, brass)
            s.line(1, 6, 1, 1, brass, 2)
            s.oval(-7, -8, 15, 14, brass)
            s.oval(-7, -8, 13, 13, "#4c7684")
            s.polygon([(-6, -5), (-2, -7), (1, -5), (-1, -2), (-3, -1)], "#a2b094")
            s.polygon([(0, -1), (5, -3), (4, 1), (1, 4)], "#92a27c")
        case "stamp":
            s.slab(-6, 1, 12, 6, walnut, ink)
            s.fill(-2, -4, 4, 7, walnut, 2)
            s.oval(-4, -7, 8, 6, "#be815c")
        case "laptop":
            s.slab(-11, -7, 22, 12, "#8e999b", "#535f66", 2)
            s.fill(-9, -6, 18, 8, "#213a46", 1)
            s.line(-1, -5, 1, -5, "#95d9cc", 0.6)
            s.polygon([(-10, 4), (10, 4), (12, 8), (-12, 8)], "#b4b9b4")
            s.fill(-7, 4, 14, 2, ink)
        case "duck":
            s.oval(-7, -1, 13, 9, "#dba13f")
            s.polygon([(-6, 1), (-9, -2), (-8, 4), (-4, 6)], "#edb74f")
            s.oval(0, -6, 8, 8, "#f3c458")
            s.polygon([(6, -3), (11, -1), (6, 0)], "#c9783d")
            s.oval(5, -4, 1.3, 1.3, ink)
        case "notes":
            s.local(-6, -6, angle: 0.13) {
                s.slab(0, 0, 12, 12, "#ead081", "#b59857")
                s.line(2, 3, 9, 3, "#968356", 0.7)
                s.polygon([(8, 9), (12, 7), (9, 11)], "#fff1b3")
            }
        case "pen-cup":
            for x: CGFloat in [-3, 0, 3] { s.line(x, 0, x * 1.4, -9 + abs(x), walnut, 1.2) }
            s.slab(-5, -3, 10, 10, brass, walnut, 2, 2)
        case "mug":
            s.oval(-6, -4, 13, 11, "#a67448")
            s.oval(2, -3, 6, 6, paper)
            s.oval(4, -2, 3, 3, walnut)
            s.oval(-5, -6, 10, 11, paper)
            s.oval(-4, -5, 8, 7, "#503324")
            s.curve(.init(x: -3, y: -2), .init(x: -2, y: -5), .init(x: 1, y: -4), "#d6ac74", 0.9)
        case "tablet":
            s.slab(-10, -7, 18, 14, "#a3a9a6", "#41484a", 1)
            s.fill(-9, -6, 16, 11, "#293b47", 1)
            s.line(8, -6, 11, 6, "#d3d1bf", 1.3)
        case "camera":
            s.slab(-9, -4, 18, 11, "#727571", ink)
            s.fill(-5, -7, 7, 4, ink, 1)
            s.oval(-3, -4, 10, 10, "#b2b1a3")
            s.oval(-2, -3, 8, 8, ink)
            s.oval(0, -2, 3, 3, "#577d88")
        case "swatches":
            for (i, color) in ["#aa6859", "#c2a669", "#698f8a"].enumerated() {
                s.local(-1, 7, angle: CGFloat(i - 1) * 0.43) {
                    s.slab(-3, -15, 6, 16, paper, "#a18c75", 1, 1)
                    s.fill(-2, -14, 4, 7, color)
                    s.fill(-2, -6, 4, 3, color + "aa")
                }
            }
            s.oval(-2, 5, 2, 2, brass)
        case "books":
            for (i, color) in [hue, walnut, "#57736d"].enumerated() {
                let y = CGFloat(3 - i * 4)
                let x = CGFloat(i % 2) - 8
                s.slab(x, y, 16, 6, color, "#453c35", 2, 1)
                s.line(x + 3, y + 4, x + 14, y + 4, paper, 0.8)
            }
        case "chart":
            s.slab(-6, -8, 13, 16, paper, "#ac9c85", 1, 1)
            for i in 0..<3 { s.fill(CGFloat(i * 3 - 4), CGFloat(1 - i * 2), 2, CGFloat(4 + i * 2), hue) }
        case "magnifier":
            s.line(1, 1, 8, 8, walnut, 3)
            s.oval(-8, -8, 13, 13, brass)
            s.oval(-6.5, -6.5, 10, 10, "#72949e")
            s.line(-4, -2, -1, -5, "#bfd9d9", 1.3)
        case "notebook":
            s.slab(-9, -6, 18, 13, paper, walnut, 1, 1)
            for y: CGFloat in [-4, -1, 2, 4] {
                s.line(-7, y, -2, y, "#a59780", 0.55)
                s.line(2, y, 7, y, "#a59780", 0.55)
                s.line(-1, y, 1, y - 0.5, ink, 0.8)
            }
        case "lamp":
            Art.glow(s.ctx, center: .init(x: -5, y: 2), radius: 13, Art.color("#ffd27c", 0.45))
            s.oval(1, 3, 9, 5, walnut)
            s.line(5, 4, 3, -7, brass, 1.7)
            s.line(3, -7, -4, -5, brass, 1.7)
            s.polygon([(-6, -7), (-2, -7), (0, -2), (-9, 0)], brass)
            s.line(-8, -0.5, -1, -2, "#ffe7ae", 1.3)
        case "plant":
            s.oval(-6, -3, 12, 11, "#b58d71")
            s.oval(-5, -4, 10, 8, "#453c30")
            for i in 0..<7 {
                s.local(0, 0, angle: CGFloat(i) * 0.9) {
                    s.polygon([(-2, -1), (0, -8), (2, -2), (0, 1)], i.isMultiple(of: 2) ? "#77977b" : "#547965")
                }
            }
        case "photo":
            s.local(-7, -6, angle: -0.12) {
                s.slab(0, 0, 15, 12, paper, "#94775b", 1, 1)
                s.fill(2, 1, 11, 8, "#9cb6b7")
                s.polygon([(2, 9), (6, 4), (8, 6), (10, 4), (13, 8), (13, 9)], "#56786a")
            }
        default: break
        }
    }

    private static func side(_ s: Surface, _ name: String, ws: CGRect, hue: String) {
        let right = ws.maxX - 4
        s.local(right - 14, ws.minY + 84) {
            switch name {
            case "plant":
                plant(s.ctx, CGRect(x: -14, y: -14, width: 28, height: 30), variant: Int(ws.minX / 10))
            case "suitcase":
                for x: CGFloat in [-3, 3] { s.line(x, -23, x, -9, "#889295", 1.5) }
                s.slab(-5, -25, 10, 3, "#424749", ink, 1)
                s.fill(-2, -13, 4, 4, ink)
                s.slab(-9, -10, 18, 25, "#e2cfaa", "#846345", 4, 4)
                for x: CGFloat in [-5, 5] {
                    s.line(x, -9, x, 13, walnut, 2)
                    s.fill(x - 1.5, 4, 3, 2, brass, 0.5)
                }
                for x: CGFloat in [-6, 4] { s.fill(x, 14, 3, 3, ink, 1) }
            case "bin":
                s.slab(-6, -4, 13, 15, "#64706e", "#3d4849", 3, 4)
                s.oval(-7, -8, 15, 10, "#929994")
                s.oval(-5.5, -7, 12, 7, ink)
            case "ring-light":
                tripod(s, x: 0, y: 13)
                Art.shadowed(s.ctx, blur: 2, offset: .init(width: 0.6, height: 1.5)) {
                    s.ctx.setStrokeColor(Art.color(ink))
                    s.ctx.setLineWidth(4)
                    s.ctx.strokeEllipse(in: CGRect(x: -10, y: -15, width: 20, height: 20))
                }
                s.ctx.saveGState()
                s.ctx.setStrokeColor(Art.color("#ffe8c9"))
                s.ctx.setLineWidth(2.4)
                s.ctx.strokeEllipse(in: CGRect(x: -10, y: -15, width: 20, height: 20))
                s.ctx.restoreGState()
            case "shelf", "cupboard":
                s.polygon([(-7,-17),(-4,-21),(14,-21),(11,-17)], "#a47a50")
                s.polygon([(11,-17),(14,-21),(14,17),(11,21)], "#4f3220")
                s.local(2, -20, scale: 0.57) { drawProp(s, "plant", hue: hue) }
                s.curve(.init(x: 4, y: -21), .init(x: 13, y: -24), .init(x: 12, y: -12), "#648158", 1.7)
                s.slab(-7, -17, 18, 38, walnut, "#473427", 4)
                for y: CGFloat in [-14, 1] {
                    s.fill(-5, y, 14, 12, "#382f2a")
                    spines(s, x: -4, baseline: y + 11, count: 4, scale: 0.68)
                }
            case "board", "whiteboard":
                // Rolling feet and brushed aluminum uprights ground the narrow glass easel.
                Art.shadowed(s.ctx, blur: 3, offset: .init(width: 1, height: 2), alpha: 0.42) {
                    s.oval(-12, 17, 25, 8, "#14181c80")
                }
                for x: CGFloat in [-7, 6] {
                    s.line(x, 10, x, 19, "#788286", 1.8)
                    s.line(x - 3, 22, x + 3, 18, "#3b4348", 2.8)
                    s.oval(x - 4.4, 21, 3, 2.4, "#1b2026")
                    s.oval(x + 1.8, 17.5, 3, 2.4, "#1b2026")
                }
                s.ctx.saveGState()
                s.ctx.concatenate(CGAffineTransform(a: 1, b: -0.15, c: 0, d: 1, tx: 0, ty: 0))
                s.polygon([(-10, -17), (-6, -21), (11, -21), (7, -17)], "#b2baba")
                s.polygon([(7, -17), (11, -21), (11, 9), (7, 13)], "#566469")
                s.fill(-10, -17, 17, 30, "#879497", 1)
                Art.vgradient(s.ctx, CGRect(x: -8.8, y: -15.8, width: 14.6, height: 26.5),
                              Art.color("#f7f4e9"), Art.color("#d9dcd4"), radius: 0.7)
                s.line(-9, -16, 6, -16, "#e1e8df80", 0.6)
                let diagram = "#465f665f"
                s.fill(-6, -11, 4, 4, "#465f6640", 0.6)
                s.fill(0, -4, 4, 3.5, "#465f6640", 0.6)
                s.line(-2, -9, 2, -9, diagram, 0.65)
                s.line(2, -9, 2, -4, diagram, 0.65)
                s.line(-6, 2, 3, 2, diagram, 0.65)
                s.line(-6, 5, 0, 5, diagram, 0.65)
                s.slab(-10, 12, 18, 3, "#606b6e", "#323a40", 1.5, 0.8)
                s.line(-5, 12, 0, 12, "#343e43", 1.1)
                s.ctx.restoreGState()
            default: break
            }
        }
    }

    static func plant(_ ctx: CGContext, _ rect: CGRect, variant: Int) {
        let s = Surface(ctx: ctx)
        let species = abs(variant % 3)
        let scale = min(rect.width / 40, rect.height / 42)
        guard scale > 0 else { return }
        s.local(rect.midX, rect.maxY - scale * 2, scale: scale) {
            Art.shadowed(ctx, blur: 3, offset: .init(width: 1, height: 2)) {
                s.oval(-8, -3, 19, 4, "#25201d6b")
            }
            let pot = ["#b55d3c", "#bcad94", "#e8ddc3"][species]
            s.polygon([(-8, -14), (8, -14), (6.3, -1), (3, 0.5), (-3, 0.5), (-6.3, -1)], pot)
            s.curve(.init(x: -6, y: -10), .init(x: -5, y: -2), .init(x: -4, y: -2), "#fff7e647", 1.2)
            if species == 1 {
                for x: CGFloat in [-5, -2, 1, 4] { s.line(x, -10, x, -2, "#fff7e655", 0.9) }
            }
            s.oval(-8, -17, 16, 7, pot)
            s.oval(-6.5, -16, 13, 4.8, "#3b3128")
            if species == 2 {
                for (i, angle) in [-1.12, 1.08, -0.72, 0.68, -0.34, 0.23].enumerated() {
                    s.local(0, -14, angle: angle) {
                        let bend: CGFloat = i.isMultiple(of: 2) ? -3 : 3
                        let green = ["#39744c", "#64935c", "#487e45"][i % 3]
                        s.curve(.zero, .init(x: -bend, y: -15), .init(x: bend, y: -23), "#425e36", 0.8)
                        for j in 1...6 {
                            let t = CGFloat(j) / 7
                            let x = bend * t * (3 * t - 2), y = -23 * t
                            for side: CGFloat in [-1, 1] {
                                let tip = x + side * (6 - t * 3)
                                let blade = CGMutablePath()
                                blade.move(to: .init(x: x, y: y))
                                blade.addQuadCurve(to: .init(x: tip, y: y - 4), control: .init(x: tip, y: y - 1))
                                blade.addQuadCurve(to: .init(x: x, y: y), control: .init(x: x + side, y: y - 3))
                                s.ctx.addPath(blade)
                                s.ctx.setFillColor(Art.color(green))
                                s.ctx.fillPath()
                            }
                        }
                    }
                }
            } else {
                for (i, angle) in [-0.35, 0.35, -1.15, 1.12, -0.72, 0.72].enumerated() {
                    let stem = CGFloat(i < 2 ? 15 : 7)
                    s.local(0, -14, angle: angle) {
                        s.line(0, 1, 0, -stem - 3, "#756344", 1.45)
                        s.local(0, -stem, scale: i < 2 ? 0.82 : 1) {
                            leaf(s, fig: species == 1, color: ["#2d6e41", "#439157", "#63b572"][i % 3])
                        }
                    }
                }
            }
        }
    }

    private static func leaf(_ s: Surface, fig: Bool, color: String) {
        let path = CGMutablePath()
        path.move(to: .zero)
        if fig {
            path.addCurve(to: .init(x: -6, y: -11), control1: .init(x: -8, y: -3), control2: .init(x: -1, y: -6))
            path.addCurve(to: .init(x: 4, y: -13), control1: .init(x: -9, y: -18), control2: .init(x: 5, y: -20))
            path.addCurve(to: .zero, control1: .init(x: 2, y: -7), control2: .init(x: 8, y: -4))
        } else {
            path.addQuadCurve(to: .init(x: -6, y: -5), control: .init(x: -8, y: 4))
            for (x, y) in [
                (-2, -6), (-6, -7), (-5, -10), (-1, -10), (-4, -12), (0, -17), (4, -12), (1, -10), (5, -10), (6, -6), (2, -5),
                (6, -4),
            ] {
                path.addLine(to: .init(x: x, y: y))
            }
            path.addQuadCurve(to: .zero, control: .init(x: 5, y: 2))
        }
        path.closeSubpath()
        s.ctx.addPath(path)
        s.ctx.setFillColor(Art.color(color))
        s.ctx.setLineWidth(0.85)
        s.ctx.setStrokeColor(Art.color("#193620"))
        s.ctx.drawPath(using: .fillStroke)
        s.curve(.zero, .init(x: 1, y: -8), .init(x: 0, y: -15), "#bbba7d99", 0.65)
        if fig { s.curve(.init(x: -5, y: -12), .init(x: -7, y: -16), .init(x: -1, y: -16), "#bbb783", 0.8) }
    }

    private static func spines(_ s: Surface, x: CGFloat, baseline: CGFloat, count: Int, scale: CGFloat = 1) {
        s.local(x, baseline, scale: scale) {
            for i in 0..<count {
                let x = CGFloat(i) * 4.7
                let h = CGFloat(8 + i * 7 % 6)
                s.local(x, 0, angle: i == count - 1 ? -0.22 : 0) {
                    s.fill(0, -h, 4, h, ["#997054", "#748b84", "#bca575", "#687481"][i % 4], 0.5)
                    s.fill(0.7, -h + 2, 2.4, 0.8, paper)
                }
            }
        }
    }

    static func wallArt(_ ctx: CGContext, _ kind: String, wallRect: CGRect, hue: String) {
        let s = Surface(ctx: ctx)
        guard wallRect.width > 0, wallRect.height > 0 else { return }
        s.local(wallRect.minX, wallRect.minY) {
            if kind == "bookshelf" || kind == "shelves" {
                ctx.scaleBy(x: wallRect.width / 112, y: wallRect.height / 74)
                for x: CGFloat in [0, 56] {
                    s.slab(x + 1, 2, 54, 72, walnut, "#4f3220", 4, 1)
                    for row in 0..<4 {
                        let y = CGFloat(5 + row * 16)
                        s.fill(x + 4, y, 48, 14, "#422e24")
                        spines(s, x: x + 6, baseline: y + 14, count: row == 1 ? 7 : 10)
                        if row == 1 {
                            s.oval(x + 41, y + 6, 8, 8, "#b9bca4")
                            s.oval(x + 43, y + 5, 4, 2, "#8f9888")
                        }
                        s.line(x + 3, y + 15, x + 51, y + 15, "#b48754", 1)
                    }
                    s.slab(x, 0, 56, 5, "#b6824e", walnut, 2, 1)
                }
                return
            }
            ctx.scaleBy(x: wallRect.width / 112, y: wallRect.height / 21)
            switch kind {
            case "map", "board", "moodboard":
                let frame = kind == "board" ? "#a5aaa7" : (kind == "moodboard" ? "#aa7848" : walnut)
                s.shadow(blur: 2, drop: 2.5) { s.slab(0, 0, 112, 21, frame, walnut, 1.5, 1) }
                let backing = kind == "board" ? "#faf8ed" : (kind == "map" ? "#efe6d2" : "#b88c5d")
                s.fill(2, 2, 108, 17, backing, 1)
                if kind == "map" {
                    for x in stride(from: 12, to: 108, by: 12) { s.line(CGFloat(x), 3, CGFloat(x), 18, "#c4cdb026", 0.5) }
                    for y: CGFloat in [6, 10, 14] { s.line(3, y, 109, y, "#97a78d55", 0.35) }
                    // Coastlines are filled without heavy outlines so the narrow parchment reads at room scale.
                    @MainActor func coast(_ points: [(CGFloat, CGFloat)], _ tint: String) {
                        s.polygon(points, tint, outlined: false)
                    }
                    coast([(8,6),(14,4),(23,4),(26,3),(30,4),(33,3),(38,5),(34,6),(31,6),(30,8),
                           (25,9),(23,11),(20,10),(15,8),(13,6)], "#9a8b70")
                    coast([(23,10),(29,10),(35,12),(33,14),(30,15),(28,18),(26,16),(26,13)], "#7d8a68")
                    coast([(35,3),(43,3),(40,5),(36,6)], "#aa9e86")
                    coast([(46,8),(50,6),(52,4),(54,4),(53,6),(57,6),(59,4),(70,4),(73,3),(84,4),
                           (94,5),(91,7),(84,7),(80,10),(78,10),(79,12),(75,10),(72,9),(69,12),(66,9),
                           (61,9),(59,10),(55,8),(52,9)], "#7d8a68")
                    coast([(47,9),(54,9),(58,10),(61,11),(58,13),(56,16),(53,17),(52,14),(50,12),(46,12)], "#9a8b70")
                    coast([(80,14),(84,14),(88,13),(92,15),(91,17),(87,17),(85,16),(81,16)], "#9a8b70")
                    s.curve(.init(x: 22, y: 7), .init(x: 40, y: 0), .init(x: 68, y: 8), brass, 0.9)
                    for x: CGFloat in [22, 68] { s.oval(x - 1, 6, 2.5, 2.5, "#db8069") }
                } else if kind == "board" {
                    for (i, x) in [13, 43, 78].enumerated() {
                        let y = CGFloat(5 + i % 2 * 4)
                        Art.stroke(
                            ctx, CGRect(x: CGFloat(x), y: y, width: 14, height: 6), Art.color([ink, brass, "#438378"][i]),
                            width: 1)
                        if i < 2 {
                            let from = CGFloat(x + 14), to = CGFloat(x + 27)
                            s.line(from, y + 3, to, y + 3, "#586d65", 0.55)
                            s.polygon([(to-2,y+2),(to,y+3),(to-2,y+4)], "#586d65", outlined: false)
                        }
                    }
                    s.fill(68, 18, 36, 3, "#919a98", 1)
                    s.fill(74, 17, 7, 2, hue, 1)
                    s.fill(84, 17, 7, 2, ink, 1)
                } else {
                    for (i, x) in [11, 27, 42, 66, 84].enumerated() {
                        s.local(CGFloat(x), 4, angle: i.isMultiple(of: 2) ? 0.10 : -0.09) {
                            s.slab(0, 0, 18, 12, paper, "#736151", 1, 0.5)
                            switch i {
                            case 0, 3:
                                s.fill(2, 1, 14, 7, i == 0 ? "#a76d53" : hue)
                                s.polygon([(2,8),(8,3),(10,6),(13,4),(16,8)], "#638175", outlined: false)
                            case 1:
                                s.fill(0, 0, 18, 12, "#e8ce7d")
                                s.line(3, 4, 14, 4, walnut, 0.6)
                            case 2:
                                Art.stroke(ctx, CGRect(x: 2, y: 2, width: 12, height: 5), Art.color("#687f85"), width: 0.6)
                                s.line(8, 2, 8, 6, "#687f85", 0.6)
                                s.fill(4, -1, 8, 2, "#d6c797")
                            default:
                                for (j, color) in [hue, "#768e83", "#ae765c"].enumerated() {
                                    s.fill(2 + CGFloat(j * 5), 2, 4, 6, color)
                                }
                            }
                            s.line(2, 9, 10, 9, walnut, 0.6)
                            s.oval(7, -0.5, 2, 2, brass)
                        }
                    }
                }
            default: break
            }
        }
    }

    private static func rug(_ s: Surface, _ r: CGRect, persian: Bool = false) {
        let border = persian ? "#513b38" : "#a89a81"
        Art.fill(s.ctx, r, Art.color(persian ? "#8f3b2e" : "#d2c6b0"), radius: 1.5)
        for inset: CGFloat in [1, 3, 7] {
            Art.stroke(s.ctx, r.insetBy(dx: inset, dy: inset), Art.color(border), width: 1, radius: 1)
        }
        if persian {
            func diamond(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat, _ color: String) {
                s.polygon([(x - w, y), (x, y - h), (x + w, y), (x, y + h)], color)
            }
            for x in stride(from: r.minX + 8, to: r.maxX - 6, by: 6) {
                for y in [r.minY + 5, r.maxY - 5] { diamond(x, y, 2, 1.4, paper) }
            }
            let y = r.midY + r.height * 0.13
            for x in stride(from: r.minX + 14, to: r.maxX - 12, by: 13) {
                for dy: CGFloat in [-12, 0, 12] { diamond(x, y + dy, 2.4, 2, "#c78b5b") }
            }
            for side: CGFloat in [-1, 1] {
                let borderX = r.midX + side * (r.width / 2 - 5)
                for by in stride(from: r.minY + 10, to: r.maxY - 8, by: 7) { diamond(borderX, by, 1.5, 2, paper) }
                for end: CGFloat in [-1, 1] {
                    let cx = r.midX + side * (r.width / 2 - 16)
                    let cy = r.midY + end * (r.height / 2 - 16)
                    for step in 0..<4 {
                        let offset = CGFloat(step) * 3.5
                        diamond(cx - side * offset, cy - end * offset, 2.7, 2, "#cc9c71")
                        diamond(cx - side * (offset + 2), cy - end * offset, 1, 1, "#473c45")
                    }
                }
            }
            diamond(r.midX, y, 22, 17, paper)
            diamond(r.midX, y, 18, 13, "#283940")
            diamond(r.midX, y, 9, 7, "#c99660")
            diamond(r.midX, y, 4, 3, "#8f3b2e")
        }
        for y in stride(from: r.minY + 4, to: r.maxY - 3, by: 3) {
            s.line(r.minX + 3, y, r.maxX - 3, y, "#e5d6b412", 0.6)
        }
        for x in stride(from: r.minX + 5, to: r.maxX - 4, by: 4) {
            s.line(x, r.minY + 2, x, r.maxY - 2, "#201e2419", 0.55)
        }
        for y in stride(from: r.minY + 2, to: r.maxY - 1, by: 2.4) {
            for x in [r.minX - 2, r.maxX] { s.line(x, y + 0.4, x + 2, y, paper, 0.8) }
        }
        s.stitch(r, "#302c2b42")
    }

    // The top and its four supports share parallel depth edges in floor space.
    private static func table(_ s: Surface, _ r: CGRect, legHeight: CGFloat, apron: CGFloat) {
        s.local(r.minX, r.minY) {
            let w = r.width, h = r.height, d = min(5, h / 5)
            let bottom = h + apron + legHeight
            s.shadow(blur: 3, drop: 2) {
                s.polygon([(7, bottom - h * 0.6), (w, bottom - h * 0.6),
                           (w - 3, bottom + 2), (5, bottom + 2)], "#48342624", outlined: false)
            }
            for rear in [true, false] {
                let y = rear ? h * 0.42 : h
                let foot = rear ? bottom - h * 0.58 : bottom
                for x in [d + (rear ? d : 0), w - d - 9 + (rear ? d : 0)] {
                    s.polygon([(x,y),(x+5,y),(x+3.6,foot),(x+1,foot)], rear ? "#87603e" : "#bf8b52")
                    s.line(x+1.4, foot-1, x+3.3, foot-1, walnut, 2)
                }
            }
            s.polygon([(0,h),(w-d,h),(w-d,h+apron),(0,h+apron)], "#a87747")
            s.polygon([(w-d,h),(w,0),(w,apron),(w-d,h+apron)], walnut)
            s.polygon([(d,0),(w,0),(w-d,h),(0,h)], "#d5a36a")
            for i in 1...5 {
                let y = h * CGFloat(i) / 6
                let x = d + CGFloat(i % 3) * w * 0.14
                s.curve(.init(x: x, y: y), .init(x: x+w*0.2, y: y-1.5),
                        .init(x: x+w*0.52, y: y+0.4), "#986a4159", 0.65)
            }
            s.line(2,h-0.8,w-d-1,h-0.8,"#f9d49b",1)
        }
    }

    private static func roundTable(_ s: Surface, _ w: CGFloat, _ h: CGFloat, top: String) {
        s.shadow(blur: 3, drop: 2.5) {
            s.oval(-w / 2, -h / 2 + 3, w, h, "#594331")
        }
        s.oval(-w / 2, -h / 2, w, h, top)
        for i in -1...1 {
            let y = CGFloat(i) * h / 5
            s.curve(.init(x: -w * 0.31, y: y), .init(x: 0, y: y - 1.6), .init(x: w * 0.28, y: y + 1), "#dec29b50", 0.75)
        }
    }

    private static func bentwood(_ s: Surface, x: CGFloat, y: CGFloat, angle: CGFloat, scale: CGFloat = 1) {
        s.local(x, y, scale: scale) {
            let side = sin(angle)
            for x: CGFloat in [-6, 6] {
                s.line(x, -2, x * 1.2, 7, "#765237", 1.6)
                s.line(x, 2, x * 1.2, 13, walnut, 1.8)
            }
            s.oval(-9, -4, 18, 10, walnut)
            s.oval(-9, -6, 18, 9, "#c49c6e")
            let spread = 7 - abs(side) * 3
            let center = 5 * side
            let tilt = 3 * side
            for sign: CGFloat in [-1, 1] {
                let x = center + sign * spread
                s.line(x, -2 + sign * tilt, x, -12 + sign * tilt, walnut, 1.6)
            }
            let left = CGPoint(x: center - spread, y: -12 - tilt)
            let right = CGPoint(x: center + spread, y: -12 + tilt)
            let crest = CGPoint(x: center, y: -17)
            s.curve(left, crest, right, ink, 3.4)
            s.curve(left, crest, right, "#a8764b", 2)
        }
    }

    private static func sofa(_ s: Surface, _ r: CGRect, seats: Int, leather: Bool, hue: String) {
        let w = r.width
        let h = r.height
        s.local(r.minX, r.minY) {
            for x in [CGFloat(3), w - 7] {
                s.slab(x, h - 4, 4, 9, walnut, ink, 2, 1)
            }
            s.slab(0, 0, w, h, walnut, "#4e3526", 4, 5)
            s.slab(3, 0, w - 6, h * 0.34, leather ? "#b86535" : "#cfb192", leather ? "#884927" : "#927459", 2.4, 4)
            let width = (w - 12) / CGFloat(seats)
            for i in 0..<seats {
                let x = 6 + CGFloat(i) * width
                s.slab(x, -4, width - 0.8, h * 0.53, leather ? "#b87c54" : "#d5bfa3", leather ? "#8b5639" : "#a2886e", 3, 4)
                s.slab(x, h * 0.34, width - 0.8, h * 0.52, leather ? "#bb7847" : "#c2a889", leather ? "#965932" : "#987d65", 2, 3)
                for dx: CGFloat in [0.32, 0.68] {
                    s.oval(x + width * dx, h * 0.56, 1.8, 1.4, "#805f46")
                }
            }
            for x in [CGFloat(0), w - 6] { s.slab(x, 3, 6, h - 6, leather ? "#ba7447" : "#c3a384", "#846044", 3, 3) }
            for (i, x) in [w * 0.18, w * 0.81].enumerated() {
                s.local(x, h * 0.37, angle: i == 0 ? -0.22 : 0.19) {
                    Art.box25D(
                        s.ctx, CGRect(x: -5, y: -4, width: 10, height: 9), top: Art.mix(hue, paper, 0.45),
                        front: Art.mix(hue, ink, 0.42), edgeHeight: 1.6, radius: 2)
                }
            }
        }
    }

    private static func coffeeTable(_ s: Surface, _ r: CGRect) {
        table(s, r, legHeight: 6, apron: 2)
        s.local(r.midX - 5, r.midY - 1, scale: 0.72, angle: -0.14) { drawProp(s, "notebook", hue: brass) }
        s.local(r.maxX - 6, r.midY - 1, scale: 0.58) { drawProp(s, "mug", hue: brass) }
    }

    private static func tripod(_ s: Surface, x: CGFloat, y: CGFloat) {
        for dx: CGFloat in [-6, 0, 6] { s.line(x, y - 6, x + dx, y + (dx == 0 ? 2 : 0), ink, 1.8) }
        s.line(x, y - 6, x, y - 19, "#a8aaa0", 1.8)
    }

    static func zone(_ ctx: CGContext, _ zone: FloorPlan.Zone, hue: String, floor: String) {
        let s = Surface(ctx: ctx)
        let r = zone.rect.insetBy(dx: 6, dy: 6)
        if zone.kind != .studio {
            let width = min(r.width, zone.kind == .library ? 214 : 175)
            rug(s, CGRect(x: r.midX - width / 2, y: r.minY, width: width, height: r.height), persian: zone.kind == .library)
        }
        let wide = r.width > r.height * 1.6
        s.local(r.midX, r.midY, scale: min(1, r.width / 135, r.height / 89)) {
            switch zone.kind {
            case .huddle:
                let w: CGFloat = wide ? 84 : 62
                bentwood(s, x: 0, y: -24, angle: 0)
                for x in [-w * 0.45, w * 0.45] { bentwood(s, x: x, y: 18, angle: x > 0 ? 2.4 : -2.4) }
                table(s, CGRect(x: -w/2, y: -16, width: w, height: 28), legHeight: 15, apron: 4)
                s.local(w/2 - 9, -10, scale: 0.8) { drawProp(s, "lamp", hue: brass) }
                s.local(-21, -8, angle: -0.18) { s.slab(-9, -2, 18, 4, "#9db3ba", "#5b7376", 1) }
                s.local(-4, -2, angle: -0.18) {
                    s.slab(-11, -6, 22, 13, paper, "#a6987b", 1, 1)
                    Art.stroke(ctx, CGRect(x: -8, y: -4, width: 12, height: 7), Art.color("#647a77"), width: 0.7)
                    s.line(-3, -4, -3, 1, "#647a77", 0.8)
                }
                for x: CGFloat in [-19, 18] { s.local(x, 3, scale: 0.48) { drawProp(s, "mug", hue: hue) } }
            case .lounge:
                let x: CGFloat = wide ? -37 : -10
                sofa(s, CGRect(x: x - 37, y: -30, width: 74, height: 31), seats: 3, leather: false, hue: hue)
                coffeeTable(s, CGRect(x: x - 19, y: 12, width: 40, height: 20))
                plant(ctx, CGRect(x: 32, y: wide ? -16 : 1, width: 30, height: 38), variant: 1)
            case .studio:
                Art.glow(ctx, center: .init(x: -15, y: 12), radius: 34, Art.color("#fff5d8", 0.48))
                for x: CGFloat in [-53, 21] {
                    tripod(s, x: x, y: 28)
                    s.line(x, -42, x, 22, "#384043", 2)
                }
                s.line(-55, -42, 23, -42, ink, 3)
                let sweep = CGMutablePath()
                sweep.move(to: .init(x: -50, y: -40))
                sweep.addLine(to: .init(x: 18, y: -40))
                sweep.addLine(to: .init(x: 18, y: 4))
                sweep.addQuadCurve(to: .init(x: 21, y: 22), control: .init(x: 18, y: 16))
                sweep.addLine(to: .init(x: 27, y: 36))
                sweep.addLine(to: .init(x: -41, y: 36))
                sweep.addLine(to: .init(x: -47, y: 22))
                sweep.addQuadCurve(to: .init(x: -50, y: 4), control: .init(x: -50, y: 16))
                sweep.closeSubpath()
                s.shadow(blur: 3, drop: 2) {
                    ctx.addPath(sweep)
                    ctx.setFillColor(Art.color(paper))
                    ctx.fillPath()
                }
                ctx.saveGState()
                ctx.addPath(sweep)
                ctx.clip()
                Art.vgradient(ctx, CGRect(x: -50, y: -40, width: 78, height: 50), Art.color("#fffdf5"), Art.color("#d6d1c6"))
                Art.vgradient(ctx, CGRect(x: -50, y: 10, width: 78, height: 27), Art.color("#d6d1c6"), Art.color("#faf7ef"))
                ctx.restoreGState()
                s.line(-50, -40, 18, -40, paper, 3)
                tripod(s, x: 46, y: 39)
                s.line(46, 32, 46, -8, "#454a4c", 2.4)
                s.local(45, -11, angle: -0.25) {
                    s.polygon([(-9,-12),(0,-16),(12,-5),(12,4),(0,12),(-11,7)], "#373b3b")
                    s.polygon([(-9,-12),(0,-16),(1,7),(-10,10)], "#fff3d8")
                }
                s.local(-29, 21) {
                    for x: CGFloat in [-6, 0, 6] { s.line(x, -1, x * 1.4, x == 0 ? 8 : 11, walnut, 2) }
                    s.oval(-9,-6,18,8,"#c49662")
                }
            case .library:
                Art.glow(ctx, center: .init(x: 7, y: 5), radius: 25, Art.color("#ffd691", 0.28))
                s.local(wide ? 62 : 39, -1) {
                    ctx.concatenate(.init(a: 0.94, b: 0.22, c: -0.16, d: 1, tx: 0, ty: 0))
                    for x: CGFloat in [-15, 12] { s.slab(x, 17, 4, 10, walnut, ink, 2, 1) }
                    s.slab(-17, -13, 34, 35, "#98592f", walnut, 5, 5)
                    s.slab(-14, -5, 28, 22, "#bb7843", "#8a4b2c", 3, 5)
                    s.slab(-15, -26, 30, 22, "#b86535", "#92512e", 3, 4)
                    for x: CGFloat in [-7, 0, 7] { s.oval(x, -18, 2, 2, "#915632") }
                    s.stitch(CGRect(x: -14, y: -18, width: 28, height: 11), "#da9f6d")
                    s.curve(.init(x: -11, y: 12), .init(x: 0, y: 15), .init(x: 11, y: 12), "#e4a16b88", 0.7)
                    for x: CGFloat in [-19, 13] { s.slab(x, -8, 6, 26, "#b47340", "#83492d", 3, 3) }
                }
                s.local(wide ? 29 : 9, -2) {
                    s.oval(-5, 4, 10, 5, walnut)
                    s.line(0, 5, 0, -20, brass, 2)
                    s.curve(.init(x: 0, y: -20), .init(x: 1, y: -34), .init(x: 13, y: -22), brass, 2)
                    Art.glow(ctx, center: .init(x: 14, y: -13), radius: 13, Art.color("#ffe2a3", 0.32))
                    s.polygon([(10, -23), (15, -23), (20, -16), (6, -16)], brass)
                    s.oval(6, -18, 14, 4, "#ffe2a3")
                }
            }
        }
    }

    private static func flutedCounter(_ s: Surface, top: CGRect, face: CGFloat) {
        let front = top.maxY - 2
        s.slab(top.minX + 2, front - 1, top.width - 4, face + 2, walnut, "#4f3220", 3)
        for x in stride(from: top.minX + 4, to: top.maxX - 4, by: 3) {
            s.line(x, front + 1, x, front + face - 3, "#9e7451", 1.2)
        }
        s.slab(top.minX, top.minY, top.width, top.height, "#efe4ce", "#ad9980", 3, 2)
    }

    static func lobbyKitchen(_ ctx: CGContext, _ plan: FloorPlan) {
        let s = Surface(ctx: ctx)
        let bar = plan.counter
        flutedCounter(s, top: bar.insetBy(dx: 0, dy: 2), face: 26)
        s.local(plan.fridge.minX, plan.fridge.minY - 16) {
            for x: CGFloat in [3, 20] { s.fill(x, 52, 4, 3, ink, 1) }
            s.polygon([(22,5),(26,0),(26,48),(22,53)], "#748184")
            s.polygon([(0,5),(4,0),(26,0),(22,5)], "#d3d6cb")
            s.slab(0, 5, 22, 48, "#b5bcba", "#687477", 2, 2)
            Art.hgradient(ctx, CGRect(x: 1, y: 6, width: 20, height: 44), Art.color("#e1e2d7"), Art.color("#939d9d"), radius: 1)
            s.line(1, 22, 21, 22, "#616d70")
            s.slab(17, 25, 2, 15, "#e8ebe0", "#595e5e", 1, 1)
        }
        s.local(plan.sink.minX, plan.sink.minY) {
            s.slab(0, 0, 18, 13, "#b3b8b2", "#56666a", 1)
            Art.vgradient(ctx, CGRect(x: 2, y: 2, width: 14, height: 9), Art.color("#46565b"), Art.color("#92a1a0"), radius: 3)
            s.oval(9, 7, 2, 2, ink)
            s.curve(.init(x: 5, y: 1), .init(x: 9, y: -6), .init(x: 10, y: 4), "#d1d6ce", 1.7)
        }
        s.local(plan.espresso.minX, plan.espresso.minY) {
            s.slab(-2, -8, 18, 26, "#bcc3be", "#647072", 3, 2)
            s.fill(0, 6, 14, 9, "#464d4c", 1)
            s.slab(-3, -9, 20, 4, "#c5ccc6", "#627074", 1, 1)
            s.oval(11, -2, 2, 2, "#8ddd9e")
            s.line(6, 8, 14, 10, ink, 1.8)
            s.fill(1, 11, 12, 4, "#969f9e", 1)
            for x: CGFloat in [3, 9] {
                s.line(x, 6, x + 2, 10, "#ced2c8", 1.5)
                s.fill(x - 1, 0, 4, 3, OfficeTheme.ink, 1)
                s.oval(x - 1, -1, 4, 2, "#bbb7a7")
            }
            s.slab(-1, 3, 16, 5, "#5a6668", ink, 1)
            for x: CGFloat in [3, 5, 7, 9, 11] { s.line(x, 12, x, 14, ink, 0.5) }
        }
        s.local(plan.fruit.midX, plan.fruit.midY) {
            s.oval(-8, -4, 16, 12, "#b55d3c")
            s.oval(-8, -5, 16, 10, paper)
            for (i, x) in [-4, 3, 0].enumerated() {
                let y = CGFloat(i == 2 ? -1 : -5)
                s.oval(CGFloat(x) - 3, y, 6, 6, ["#bd7052", "#e9ad53", "#9faa65"][i])
                s.oval(CGFloat(x) - 1.5, y + 1, 1.5, 1.2, "#ffdfaa")
                s.line(CGFloat(x), y, CGFloat(x) + 0.7, y - 1.1, walnut, 0.8)
            }
        }
        s.local(plan.cooler.midX, plan.cooler.midY) {
            s.slab(-8, -10, 16, 34, "#e6e6dd", "#89928e", 3)
            s.fill(-5, 0, 10, 12, "#6b777a", 1)
            s.line(-3, 1, -3, 4, "#d08873", 1.8)
            s.line(2, 1, 2, 4, "#83aec0", 1.8)
            s.slab(-6, -24, 12, 16, "#9bc8d5", "#6097ac", 3, 4)
            s.oval(-5, -25, 10, 4, "#c2e1e5")
            s.line(-3, -21, -3, -14, "#dfedef", 1.3)
        }
    }

    static func lobbyLounge(_ ctx: CGContext, _ plan: FloorPlan) {
        let s = Surface(ctx: ctx)
        let seating = plan.sofa.union(plan.coffeeTable)
        rug(s, seating.insetBy(dx: -5, dy: -9))
        sofa(s, plan.sofa, seats: 3, leather: true, hue: "#a36b48")
        coffeeTable(s, plan.coffeeTable)
        for table in plan.cafeTables {
            s.local(table.midX, table.midY) {
                // Three inward-facing seats, with their bentwood backs projecting beyond the tabletop.
                bentwood(s, x: 0, y: -table.height * 0.60, angle: 0, scale: 0.85)
                for direction: CGFloat in [-1, 1] {
                    bentwood(s, x: direction * table.width * 0.58, y: table.height * 0.35,
                             angle: direction * 2.12, scale: 0.85)
                }
                for x: CGFloat in [-8, 8] {
                    for y: CGFloat in [8, 16] { s.line(0, 11, x, y, ink, 2.2) }
                }
                s.line(0, -3, 0, 12, "#4b4943", 3.8)
                roundTable(s, table.width, table.height * 0.63, top: "#cc9963")
                s.local(2, 0, scale: 0.48) { drawProp(s, "mug", hue: brass) }
            }
        }
        let desk = plan.reception
        s.local(desk.minX, desk.minY) {
            flutedCounter(s, top: CGRect(x: 0, y: -7, width: desk.width, height: 14), face: 17)
            s.oval(28, 4, 11, 3, "#7a807b")
            s.slab(25, -3, 16, 8, ink, "#42494b", 1.5, 1)
            s.fill(27, -2, 12, 4, "#536869", 1)
            s.line(33, 5, 33, 7, ink, 2)
            s.local(62, 3, scale: 0.68) { drawProp(s, "lamp", hue: brass) }
        }
    }

    static let chairTexture: SKTexture = Art.texture(CGSize(width: 48, height: 50)) { ctx in
        let s = Surface(ctx: ctx)
        s.shadow(blur: 2, drop: 1) { s.oval(8, 39, 33, 6, "#26180c30") }
        for (x, y): (CGFloat, CGFloat) in [(8,38),(14,45),(34,45),(40,38),(25,32)] {
            s.line(24, 38, x, y, "#343c3c", 2.6)
            s.oval(x-2, y-1, 4, 3, ink)
        }
        s.slab(22, 30, 5, 10, "#b1b9b4", "#657175", 2)
        s.slab(10, 23, 28, 13, "#555452", "#292e2e", 4, 5)
        for x: CGFloat in [6, 37] {
            s.line(x+2, 25, x+2, 32, "#626967", 2)
            s.slab(x, 21, 5, 10, "#585652", "#2f3130", 2, 2)
        }
        s.slab(11, 5, 26, 23, walnut, "#392b22", 3, 6)
        s.slab(13, 6, 22, 19, "#575956", "#353b3c", 2, 5)
        for y: CGFloat in [9,12,15,18,21] {
            s.curve(.init(x: 16,y: y), .init(x: 24,y: y+2), .init(x: 32,y: y), "#858680", 0.65)
        }
    }

    /// The office chair seen from behind with someone in it, in two parts so the sitter sorts
    /// between them: the seat, base and arms under the person…
    static let chairSeatBehind: SKTexture = Art.texture(CGSize(width: 48, height: 50)) { ctx in
        let s = Surface(ctx: ctx)
        s.shadow(blur: 2, drop: 1) { s.oval(8, 39, 33, 6, "#26180c30") }
        for (x, y): (CGFloat, CGFloat) in [(8,38),(14,45),(34,45),(40,38),(25,32)] {
            s.line(24, 38, x, y, "#343c3c", 2.6)
            s.oval(x-2, y-1, 4, 3, ink)
        }
        s.slab(22, 29, 5, 11, "#b1b9b4", "#657175", 2)
        s.slab(10, 24, 28, 9, "#4a4a47", "#292e2e", 3, 4)
        for x: CGFloat in [7, 36] {
            s.line(x+2.5, 22, x+2.5, 30, "#626967", 2)
            s.slab(x, 18, 5, 7, "#585652", "#2f3130", 2, 2)
        }
    }

    /// …and the back of the backrest over them (seat height up to mid-back).
    static let chairBackrestBehind: SKTexture = Art.texture(CGSize(width: 48, height: 50)) { ctx in
        let s = Surface(ctx: ctx)
        s.slab(22.5, 29, 3, 6, "#7c8480", "#4b5250", 1, 1)
        s.slab(12, 13, 24, 19, walnut, "#392b22", 3, 6)
        s.slab(14, 15, 20, 14, "#3d3f3c", "#262928", 1.5, 5)
        for y: CGFloat in [18, 21, 24, 27] {
            s.curve(.init(x: 16.5, y: y), .init(x: 24, y: y + 1.6), .init(x: 31.5, y: y), "#5d605b", 0.6)
        }
    }

    static let robotTexture: SKTexture = Art.texture(CGSize(width: 34, height: 42)) { ctx in
        let s = Surface(ctx: ctx)
        s.shadow(blur: 1.4, drop: 1) { s.oval(4, 35, 25, 4, "#26180c42") }
        for x: CGFloat in [5, 19] {
            s.slab(x, 31, 9, 8, "#4c575a", "#2a3033", 2, 3)
            for dx: CGFloat in [2,4,6] { s.line(x+dx, 35, x+dx-0.6, 37, "#858e88", 0.8) }
        }
        s.slab(7, 18, 20, 17, "#f4f3eb", "#a7b6b3", 3, 7)
        s.curve(.init(x: 9,y: 25), .init(x: 16,y: 28), .init(x: 25,y: 24), "#71b6ac", 1.6)
        s.oval(3, 22, 6, 9, "#dadcd4")
        s.line(12, 6, 11, 1.5, "#8d9a98", 1)
        s.oval(10, 0.5, 2.2, 2.2, "#73c6be")
        for x: CGFloat in [2, 26] { s.slab(x, 10, 5, 8, "#c7cfcd", "#929e9e", 1.5, 2) }
        s.slab(4, 3, 25, 19, "#fffdf4", "#afbbb8", 3, 8)
        s.slab(7, 8, 20, 10, "#34464c", "#17272d", 2, 4)
        for x: CGFloat in [12, 20] {
            Art.glow(ctx, center: .init(x: x+1.5,y: 13), radius: 3.5, Art.color("#2dd4bf",0.45))
            s.oval(x, 11, 3, 4, "#2dd4bf")
        }
        s.line(9, 10, 14, 9, "#c6ece582", 0.8)
        s.local(21, 24, angle: -0.18) {
            s.slab(0, 0, 9, 11, "#cc9b64", walnut, 1, 1)
            s.fill(2, 1, 5, 8, paper)
            s.fill(3, -0.5, 3, 2, "#8b918c", 0.5)
            for y: CGFloat in [4, 6] { s.line(3, y, 6, y, walnut, 0.55) }
        }
        s.oval(28, 25, 4.5, 5, "#e7e5db")
    }
}
