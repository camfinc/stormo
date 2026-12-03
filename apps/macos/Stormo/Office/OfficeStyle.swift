import Foundation
import SwiftUI

/// Visual style for the live Office floor: Studio (#1 default), Blueprint (#3), or Classic (dark 2.5D).
enum OfficeStyle: String, CaseIterable, Identifiable {
    case studio, blueprint, classic

    var id: String { rawValue }

    var title: String {
        switch self {
        case .studio: "Studio"
        case .blueprint: "Blueprint"
        case .classic: "Classic"
        }
    }

    var symbol: String {
        switch self {
        case .studio: "sun.max"
        case .blueprint: "ruler"
        case .classic: "moon.stars"
        }
    }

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
