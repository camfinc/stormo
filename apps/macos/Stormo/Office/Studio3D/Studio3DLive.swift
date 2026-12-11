import Foundation
import QuartzCore
import RealityKit
import StormoKit

/// The 3D floor's people and robot driven by the same timeline as the 2D floor: OfficePlayback
/// (the core decides where everyone is; every viewer shows the same). Each frame places them,
/// turns them the way they face, and switches their clip with their pose.
@MainActor final class Studio3DLive {
    /// The ground floor's plan (the robot's); each person walks their own storey's (`plans`).
    var plan: FloorPlan
    var plans: [String: FloorPlan] = [:]
    let playback = OfficePlayback()
    /// Each person's entity and the model it was built from (male-a, female-a).
    var people: [String: (entity: Entity, model: String)] = [:]
    var robot: Entity?
    /// Clips by "model/clip", loaded once and played on any entity with the same skeleton.
    var clips: [String: AnimationResource] = [:]
    private var playing: [String: String] = [:]
    /// Each mover's clip and when it started (the Metal renderer poses them from it).
    private(set) var clipState: [String: (clip: String, start: TimeInterval)] = [:]
    let k: Float

    init(plan: FloorPlan, k: Float) {
        self.plan = plan
        self.k = k
    }

    /// Which clip a pose shows.
    static func clip(for pose: Pose) -> String {
        switch pose {
        case .sitIdle, .sitType, .sitRelax, .sofa: "sit"
        case .walk: "walk"
        case .coffee: "holding-right"
        case .stretch, .stand: "idle"
        }
    }

    /// The sitting clip is a quarter turn round from the others (its legs point along the model's
    /// -x): turned back by this, a seated person faces the way they sit (their desk).
    static let sitTurn: Float = .pi / 2
    /// How high the sitting clip is lifted to sit on a desk chair's cushion, and on a sofa's (metres).
    static let chairSeat: Float = 0.3, sofaSeat: Float = 0.22

    /// Facing in the floor's terms to a turn about y (the models face +z, the viewer: "down").
    static func turn(_ f: Facing) -> Float {
        switch f {
        case .down: 0
        case .up: .pi
        case .right: .pi / 2
        case .left: -.pi / 2
        }
    }

    func tick(fleet: Fleet, now: Int64) {
        for a in fleet.agents {
            guard let (e, model) = people[a.id], let f = playback.frame(for: a, plan: plans[a.id] ?? plan, now: now) else { continue }
            e.isEnabled = !f.away
            guard !f.away else { continue }
            let seated = f.pose.seated
            let clip = Studio3DSpike.forcedClip ?? Self.clip(for: f.pose)
            // On the chair's cushion (a little back from the desk), or on the sofa's.
            let lift: Float = seated ? Self.chairSeat : f.pose == .sofa ? Self.sofaSeat : 0
            e.position = [Float(f.point.x) * k, lift, Float(f.point.y + (seated ? Studio3DRenderView.seatBack : 0)) * k]
            e.orientation = simd_quatf(angle: Self.turn(f.facing) + (clip == "sit" ? Self.sitTurn : 0), axis: [0, 1, 0])
            if playing[a.id] != clip {
                playing[a.id] = clip
                clipState[a.id] = (clip, CACurrentMediaTime())
                if !Studio3DSpike.metal, let anim = clips["\(model)/\(clip)"] { e.playAnimation(anim.repeat(), transitionDuration: 0.25) }
            }
        }
        if let robot, let r = fleet.robot {
            let f = playback.robotFrame(r, plan: plan, now: now)
            robot.position = [Float(f.point.x) * k, 0, Float(f.point.y) * k]
            robot.orientation = simd_quatf(angle: f.rolling ? (f.facingLeft ? -.pi / 2 : .pi / 2) : 0, axis: [0, 1, 0])
            let clip = f.rolling ? "walk" : "idle"
            if playing["robot"] != clip {
                playing["robot"] = clip
                clipState["robot"] = (clip, CACurrentMediaTime())
                if !Studio3DSpike.metal, let anim = clips["robot/\(clip)"] { robot.playAnimation(anim.repeat(), transitionDuration: 0.25) }
            }
        }
    }
}
