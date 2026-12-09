import AppKit
import StormoKit

/// The spiral stairs of a building with storeys (FloorPlan.stairs), from above: treads fanned
/// round a newel post, and which way they go from this storey.
enum StairArt {
    struct Ink {
        var tread: CGColor?
        var line: CGColor
        var text: NSColor
    }

    static func draw(_ ctx: CGContext, _ plan: FloorPlan, ink: Ink) {
        guard let s = plan.stairs, let storey = plan.storey else { return }
        let c = CGPoint(x: s.midX, y: s.midY), r = s.width / 2 - 3
        let disc = CGRect(x: c.x - r, y: c.y - r, width: 2 * r, height: 2 * r)
        if let tread = ink.tread {
            ctx.setFillColor(tread)
            ctx.fillEllipse(in: disc)
        }
        ctx.setStrokeColor(ink.line)
        ctx.setLineWidth(1.2)
        ctx.strokeEllipse(in: disc)
        for i in 0..<14 {
            let a = CGFloat(i) * 2 * .pi / 14
            Art.line(ctx, CGPoint(x: c.x + cos(a) * 6, y: c.y + sin(a) * 6), CGPoint(x: c.x + cos(a) * r, y: c.y + sin(a) * r), ink.line, width: 0.8)
        }
        Art.circle(ctx, c, 6, ink.line)
        let words = [storey.index < storey.count - 1 ? "UP" : nil, storey.index > 0 ? "DOWN" : nil].compactMap { $0 }.joined(separator: " · ")
        let t = Art.attributed(words, Art.font(7, mono: true), ink.text, kern: 1)
        _ = Art.text(t, at: CGPoint(x: s.midX - t.size().width / 2, y: s.minY - t.size().height - 3))
    }
}
