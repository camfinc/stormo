import CoreGraphics

/// The office floor's layers, bottom to top, in one place. Studio sorts the world (people, chairs,
/// the robot, the glass) by depth within `depth`; everything a person reads (labels) sits above it,
/// and the far view's scrim and tiles above that.
enum OfficeZ {
    static let floor: CGFloat = 0
    /// Studio's window light for the hour.
    static let daylight: CGFloat = 0.1
    /// Desks' click targets.
    static let deskHit: CGFloat = 0.5
    /// Studio's night grade over the floor and its baked furniture (screens, lamps and people keep
    /// their own light above it); Blueprint's links.
    static let grade: CGFloat = 1
    static let link: CGFloat = 1
    /// Classic's chairs (under the people at `seated`).
    static let chair: CGFloat = 1
    static let conduit: CGFloat = 1.4
    static let trail: CGFloat = 1.5
    /// Screens, rack lights, clocks, slots, blades.
    static let fixture: CGFloat = 2
    static let selection: CGFloat = 2.4
    static let rackHit: CGFloat = 2.5
    static let sticky: CGFloat = 3
    /// Studio's depth-sorted world: a floor point's depth maps into this range.
    static let depth: ClosedRange<CGFloat> = 4...12
    /// Classic and Blueprint: people seated, and on their feet.
    static let seated: CGFloat = 10
    static let standing: CGFloat = 11
    static let tag: CGFloat = 20
    static let bubble: CGFloat = 21
    static let marker: CGFloat = 22
    static let robot: CGFloat = 23
    static let scrim: CGFloat = 24
    static let tile: CGFloat = 25
    /// A hovered or selected person's tag, over a far room's scrim.
    static let focused: CGFloat = 26
}
