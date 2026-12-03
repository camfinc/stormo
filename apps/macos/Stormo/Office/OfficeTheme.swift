import CoreGraphics

enum OfficeTheme {
    static let wallCap = "#17171b"
    static let wallBevel = "#2c2b33"
    static let wallFaceTop = "#26252c"
    static let wallFaceBottom = "#1c1b22"
    static let baseboard = "#111115"
    static let hallFloor = "#15161a"
    static let hallTileAlt = "#191a20"
    static let hallTrim = "#282932"
    static let glassTint = "#7dd3fc"
    static let glassMullion = "#2b303a"
    static let ink = "#f2efe9"
    static let ink2 = "#b8b2a8"
    static let ink3 = "#7e7972"
    static let line = "#2c2d35"
    static let pillBg = "#111217"

    static func deskTop(floor: String) -> String {
        switch floor {
        case "wood": "#5c4532"
        case "carpet": "#3f4654"
        case "concrete": "#534d46"
        case "library": "#4e3f2f"
        default: "#454852"
        }
    }

    static func deskFront(floor: String) -> String {
        switch floor {
        case "wood": "#3a2b1e"
        case "carpet": "#282d38"
        case "concrete": "#36322d"
        case "library": "#31271c"
        default: "#2b2e36"
        }
    }

    static func daylight(hour: Int) -> (hex: String, alpha: CGFloat) {
        switch hour {
        case 6..<10: ("#ffdca8", 0.14)
        case 10..<16: ("#e6f2ff", 0.11)
        case 16..<19: ("#ffb56b", 0.15)
        default: ("#8ab4f8", 0.08)
        }
    }

    /// The dots from docs/brand/mark.svg in their original 64-point coordinate system.
    static let stormoSpiral: [(x: CGFloat, y: CGFloat, r: CGFloat, hex: String)] = [
        (26.84, 30.98, 1.05, "#2dd4bf"),
        (31.08, 37.70, 1.26, "#32d0c2"),
        (25.11, 41.74, 1.47, "#37ccc6"),
        (18.49, 40.52, 1.68, "#3cc7c9"),
        (13.85, 35.91, 1.89, "#41c3cc"),
        (12.10, 29.72, 2.10, "#46bfd0"),
        (13.24, 23.45, 2.32, "#4bbbd3"),
        (16.78, 18.21, 2.53, "#50b6d6"),
        (21.98, 14.68, 2.74, "#55b2da"),
        (28.06, 13.20, 2.95, "#59aedd"),
        (34.26, 13.79, 3.16, "#5eaae1"),
        (39.96, 16.30, 3.38, "#63a5e4"),
        (44.63, 20.37, 3.59, "#68a1e7"),
        (47.94, 25.61, 3.80, "#6d9deb"),
        (49.67, 31.54, 4.01, "#7299ee"),
        (49.78, 37.71, 4.22, "#7794f1"),
        (48.30, 43.69, 4.43, "#7c90f5"),
        (45.38, 49.11, 4.65, "#818cf8"),
    ]

    static func drawStormoSpiral(_ ctx: CGContext, in rect: CGRect, alpha: CGFloat = 1, monoColor: CGColor? = nil) {
        guard !rect.isEmpty else { return }
        let scale = min(rect.width, rect.height) / 64
        ctx.saveGState()
        ctx.translateBy(x: rect.midX - 32 * scale, y: rect.midY - 32 * scale)
        ctx.scaleBy(x: scale, y: scale)
        ctx.setAlpha(alpha)
        for dot in stormoSpiral {
            Art.circle(ctx, CGPoint(x: dot.x, y: dot.y), dot.r, monoColor ?? Art.color(dot.hex))
        }
        ctx.restoreGState()
    }
}
