import AppKit
import SpriteKit
import StormoKit

enum BlueprintArt {
    static let paperColor = "#f3efe6"
    static let inkColor = "#1c1f26"

    static func texture(_ input: BuildingArt.Input) -> SKTexture {
        BuildingArt.texture(input)
    }
}
