import Foundation
import SwiftUI
import StormoKit

/// Visual style for the live Office floor: Studio (#1 default), Studio 3D (the same floor built in
/// 3D, Office/Studio3D), Blueprint (#3), or Classic (dark 2.5D).
enum OfficeStyle: String, CaseIterable, Identifiable {
    case studio, studio3D = "studio3d", blueprint, classic

    var id: String { rawValue }

    var title: String {
        switch self {
        case .studio: "Studio"
        case .studio3D: "Studio 3D"
        case .blueprint: "Blueprint"
        case .classic: "Classic"
        }
    }

    var symbol: String {
        switch self {
        case .studio: "sun.max"
        case .studio3D: "cube"
        case .blueprint: "ruler"
        case .classic: "moon.stars"
        }
    }

    /// The floor shapes this style lays out to; past them the view shows a margin. Studio and
    /// Blueprint keep rooms near their concepts' wide proportions (about 1.6–1.8:1) instead of
    /// stretching them into tall, empty slabs; Classic fills any window.
    var shapes: ClosedRange<CGFloat> {
        switch self {
        case .studio, .studio3D, .blueprint: 1.6...2.4
        case .classic: FloorPlan.aspectRange
        }
    }

    /// How deep each office's back wall is: Studio draws it as a tall face in elevation.
    var wallReserve: CGFloat {
        sprites == .studio ? StudioArt.wallFaceHeight : FloorPlan.wallFaceHeight
    }

    /// The style the 2D (SpriteKit) floor draws in: Studio 3D's 2D counterpart is Studio.
    var sprites: OfficeStyle { self == .studio3D ? .studio : self }

    /// Whether the server racks stand at the back wall (drawn in elevation) or mid-room.
    var racksAtBackWall: Bool { sprites == .studio }

    private static let key = "office.style"

    static var saved: OfficeStyle {
        #if DEBUG
        if let raw = ProcessInfo.processInfo.environment["STORMO_OFFICE_STYLE"],
           let s = OfficeStyle(rawValue: raw.lowercased()) {
            return s
        }
        #endif
        return AppModel.defaults.string(forKey: key).flatMap(OfficeStyle.init(rawValue:)) ?? .studio
    }

    func save() {
        AppModel.defaults.set(rawValue, forKey: Self.key)
    }
}
