import AppKit
import SpriteKit
import StormoKit

enum StudioArt {
    static let wallColor = "#2d241e"
    static let wallFaceHeight: CGFloat = 44

    static func texture(_ input: BuildingArt.Input) -> SKTexture {
        BuildingArt.texture(input)
    }

    static func daylightTexture(plan: FloorPlan, hour: Int) -> SKTexture {
        Art.texture(plan.size) { _ in }
    }
}
