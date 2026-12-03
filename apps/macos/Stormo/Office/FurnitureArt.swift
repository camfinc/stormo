import AppKit
import SpriteKit
import StormoKit

enum FurnitureArt {
    static func workstation(_ ctx: CGContext, _ ws: FloorPlan.Workstation, agent: FleetAgent?, look: OfficeLook) {
        BuildingArt.workstation(ctx, ws, agent: agent, look: look)
    }

    static func zone(_ ctx: CGContext, _ zone: FloorPlan.Zone, hue: String, floor: String) {
        Art.fill(ctx, zone.rect, Art.color(OfficeTheme.pillBg, 0.25), radius: 8)
    }

    static func wallArt(_ ctx: CGContext, _ kind: String, wallRect: CGRect, hue: String) {
        BuildingArt.wallArt(ctx, kind, topRight: CGPoint(x: wallRect.maxX, y: wallRect.minY + 4))
    }

    static func plant(_ ctx: CGContext, _ rect: CGRect, variant: Int) {
        BuildingArt.plant(ctx, rect)
    }

    static func lobbyKitchen(_ ctx: CGContext, _ plan: FloorPlan) {}

    static func lobbyLounge(_ ctx: CGContext, _ plan: FloorPlan) {}

    static let chairTexture: SKTexture = Art.texture(CGSize(width: 48, height: 46)) { ctx in
        let r = CGRect(x: 4, y: 3, width: 40, height: 36)
        Art.fill(ctx, r, Art.color("#1b242e"), radius: 13)
    }
}
