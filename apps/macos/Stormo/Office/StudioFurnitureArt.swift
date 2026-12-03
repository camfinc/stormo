import AppKit
import SpriteKit
import StormoKit

enum StudioFurnitureArt {
    static func workstation(_ ctx: CGContext, _ ws: FloorPlan.Workstation, agent: FleetAgent?, look: OfficeLook) {
        FurnitureArt.workstation(ctx, ws, agent: agent, look: look)
    }

    static func zone(_ ctx: CGContext, _ zone: FloorPlan.Zone, hue: String, floor: String) {
        FurnitureArt.zone(ctx, zone, hue: hue, floor: floor)
    }

    static func wallArt(_ ctx: CGContext, _ kind: String, wallRect: CGRect, hue: String) {
        FurnitureArt.wallArt(ctx, kind, wallRect: wallRect, hue: hue)
    }

    static func plant(_ ctx: CGContext, _ rect: CGRect, variant: Int) {
        FurnitureArt.plant(ctx, rect, variant: variant)
    }

    static func lobbyKitchen(_ ctx: CGContext, _ plan: FloorPlan) {
        FurnitureArt.lobbyKitchen(ctx, plan)
    }

    static func lobbyLounge(_ ctx: CGContext, _ plan: FloorPlan) {
        FurnitureArt.lobbyLounge(ctx, plan)
    }

    static let chairTexture: SKTexture = FurnitureArt.chairTexture
    static let robotTexture: SKTexture = RobotArt.body
}
