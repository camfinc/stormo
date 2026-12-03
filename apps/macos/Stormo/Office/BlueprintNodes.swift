import AppKit
import SpriteKit
import StormoKit

final class BlueprintTokenNode: SKNode {
    let agentID: String

    init(agentID: String) {
        self.agentID = agentID
        super.init()
        name = "agent:\(agentID)"
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }

    func configure(name: String, avatar: NSImage?, mode: OfficeMode, hue: String, selected: Bool) {}
}

enum BlueprintLabelArt {
    static func tag(name: String, status: String, ring: String, stacked: Bool) -> SKTexture {
        LabelArt.tag(name: name, status: status, ring: ring, hue: ring, avatar: nil, stacked: stacked)
    }

    static func clock(city: String, time: String, size: CGSize) -> SKTexture {
        LabelArt.clock(city: city, time: time, night: false, colon: true, size: size)
    }

    static func room(name: String, hue: String, summary: RoomSummary) -> SKTexture {
        LabelArt.room(name: name, hue: hue, summary: summary)
    }

    static func bubble(_ text: String, thinking: Bool) -> SKTexture {
        LabelArt.bubble(text, thinking: thinking)
    }

    static func marker(_ text: String, alert: Bool) -> SKTexture {
        LabelArt.marker(text, alert: alert)
    }

    static func rackSub(_ text: String, color: String, width: CGFloat) -> SKTexture {
        LabelArt.rackSub(text, color: color, width: width)
    }

    static func blade(_ id: String, color: String, size: CGSize) -> SKTexture {
        LabelArt.blade(id, color: color, size: size)
    }

    static let robotTexture: SKTexture = RobotArt.body
}

enum BlueprintConduit {
    static func makeNode(plan: FloorPlan, from coreRect: CGRect, to target: CGPoint, floorHeight: CGFloat, still: Bool) -> SKNode {
        SKNode()
    }

    static func makeTrail(from deskSeat: CGPoint, to current: CGPoint, floorHeight: CGFloat) -> SKShapeNode {
        SKShapeNode()
    }
}
