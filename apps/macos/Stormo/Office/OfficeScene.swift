import AppKit
import SpriteKit
import StormoKit

/// What the office's inspector shows.
enum OfficeSelection: Hashable {
    case agent(String)
    case core
    case robot
    case vacant(String)
}

/// The office floor as a SpriteKit scene. The building is one texture; desks' screens and chairs,
/// the racks' lights, clocks, people and the robot are nodes over it, moved by server time.
final class OfficeScene: SKScene {
    var onSelect: (OfficeSelection?) -> Void = { _ in }
    /// A double-click (or Return) on a person: show what it has been doing.
    var onOpen: (String) -> Void = { _ in }
    var menuForAgent: (String) -> NSMenu? = { _ in nil }
    var selection: OfficeSelection? {
        didSet {
            showSelection()
            // Blueprint shows a person's full tag only while selected or hovered.
            if style == .blueprint, let fleet {
                let now = serverNow
                for a in fleet.agents { updateTag(a, mode: modes[a.id] ?? .unknown, now: now, force: false) }
            }
        }
    }
    var style: OfficeStyle = .studio {
        didSet {
            guard style != oldValue else { return }
            backgroundColor = floorBackground
            if plan != nil {
                // Styles lay the floor out differently (shape, wall depth): a new plan, unless
                // both lay it out the same way.
                let same = style.shapes == oldValue.shapes && style.wallReserve == oldValue.wallReserve
                    && style.racksAtBackWall == oldValue.racksAtBackWall
                rebuild(keeping: same ? plan : nil)
                refresh(force: true)
                update(ProcessInfo.processInfo.systemUptime)
            }
        }
    }
    var reduceMotion = false {
        didSet {
            guard reduceMotion != oldValue else { return }
            if reduceMotion, cam.action(forKey: "focusEase") != nil { placeCamera() }
            if style == .blueprint {
                conduits.values.forEach { $0.removeFromParent() }
                conduits.removeAll()
            }
            playback.reduceMotion = reduceMotion
            refresh(force: true)
        }
    }

    private(set) var plan: FloorPlan?
    private let world = SKNode()
    private let cam = SKCameraNode()
    private let playback = OfficePlayback()
    private var fleet: Fleet?
    private var look = OfficeLook(instance: nil)
    private var clockOffset: Int64 = 0
    private var avatars: [String: NSImage] = [:]
    private var rosterKey = ""
    /// The fleet by id and each agent's mode, as of the last refresh (read every frame).
    private var agentsByID: [String: FleetAgent] = [:]
    private var modes: [String: OfficeMode] = [:]

    private var floorBackground: NSColor {
        switch style {
        case .classic: Art.nsColor(OfficeTheme.wallCap)
        case .studio, .studio3D: Art.nsColor(StudioArt.wallColor)
        case .blueprint: Art.nsColor(BlueprintArt.paperColor)
        }
    }

    private var trails: [String: (end: CGPoint, node: SKNode)] = [:]
    /// Studio's window light for the hour: a patch per beam.
    private var studioWash: SKNode?
    private var studioGlass: SKSpriteNode?
    /// Studio's night: a multiply over the floor and its baked furniture (under screens, lamps,
    /// people and labels, which keep their own light).
    private var studioGrade: SKSpriteNode?
    private var washHour: Int?
    private var people: [String: SKNode] = [:]
    private var chairs: [String: SKSpriteNode] = [:]
    /// Studio: the backrest of a chair seen from behind, over its sitter (a child of the chair).
    private var chairBacks: [String: SKSpriteNode] = [:]
    private var chairState: [String: String] = [:]
    private var screens: [String: [ScreenNode]] = [:]
    private var stickies: [String: SKSpriteNode] = [:]
    private var tags: [String: SKSpriteNode] = [:]
    private var tagKeys: [String: String] = [:]
    private var bubbles: [String: SKSpriteNode] = [:]
    private var reviewMarkers: [String: SKSpriteNode] = [:]
    private var alertMarkers: [String: SKSpriteNode] = [:]
    private var daylight: DaylightLayer?
    private var deskLights: [String: DeskLightNode] = [:]
    private var steam: EspressoSteam?
    private var rackHalo: RackHalo?
    private var conduits: [String: SKNode] = [:]
    private var monitorRects: [String: [CGRect]] = [:]
    private var robot: RobotNode?
    private var coreLEDs: [SKSpriteNode] = []
    private var slots: [SKSpriteNode] = []
    private var blades: [SKSpriteNode] = []
    private var rackSub = SKSpriteNode()
    /// Blueprint: the SWARM CORE telemetry callout's text (its leader is in the floor).
    private var callout: SKSpriteNode?
    private var rackHighlight = SKShapeNode()
    private var clocks: [(node: SKSpriteNode, clock: InstanceLook.Clock, rect: CGRect)] = []
    private var lastSecond = 0
    private var lens = OfficeCamera(fit: 1)
    private var panOffset = CGPoint.zero
    /// What the floor shows at the camera's distance, and how much its labels grow against it.
    private var detail = OfficeDetail.near
    private var labelScale: CGFloat = 0
    /// Rooms from far away: a scrim over the room and its counts.
    private var roomTiles: [(unit: String, rect: CGRect, scrim: SKSpriteNode, tile: SKSpriteNode)] = []
    private var vacantRings: [String: [SKShapeNode]] = [:]
    private var robotRing = false
    /// The person under the pointer: its tag shows in full whatever the distance.
    private var hovered: String?
    private var focusedAt: TimeInterval = 0
    /// False until the floor has been laid out for the view's settled size: the scene starts at a
    /// placeholder size, and showing that layout would jump when the real one replaces it.
    private var revealed = false

    override init(size: CGSize) {
        super.init(size: size)
        scaleMode = .resizeFill
        // The floor fills the view (it is laid out to the view's shape); while a resize is under way
        // the gap, if any, is the colour of its outer wall, so it reads as more wall.
        backgroundColor = floorBackground
        world.alpha = 0
        addChild(world)
        addChild(cam)
        camera = cam
    }

    @available(*, unavailable) required init?(coder: NSCoder) { fatalError() }

    override func didChangeSize(_ oldSize: CGSize) {
        super.didChangeSize(oldSize)
        placeCamera()
        // Once the resize settles, lay the floor out again for the new shape.
        guard plan != nil, size.width > 0, size.height > 0 else { return }
        guard !revealed || needsRelayout else { return }
        removeAction(forKey: "relayout")
        // Before the first reveal, settle quickly (the view is still finding its size); after it,
        // wait out a live resize.
        run(.sequence([.wait(forDuration: revealed ? 0.3 : 0.1), .run { [weak self] in self?.settle() }]), withKey: "relayout")
    }

    /// Whether the floor's shape no longer matches the view's.
    private var needsRelayout: Bool {
        guard let plan, size.width > 0, size.height > 0 else { return false }
        let want = min(max(size.width / size.height, style.shapes.lowerBound), style.shapes.upperBound)
        return abs(plan.size.width / plan.size.height - want) > 0.01
    }

    /// Lays the floor out for the current size if needed, then shows it (once).
    private func settle() {
        if needsRelayout {
            rebuild()
            refresh(force: true)
        }
        guard !revealed, view != nil else { return }
        revealed = true
        world.run(.fadeIn(withDuration: reduceMotion ? 0 : 0.15))
    }

    // MARK: Data

    /// The storey shown, in a building of several (OfficeView's floor control).
    private var storey: FloorPlan.Storey?

    func apply(fleet: Fleet, look: OfficeLook, clockOffset: Int64, avatars: [String: NSImage], storey: FloorPlan.Storey? = nil) {
        let avatarsChanged = Set(avatars.keys) != Set(self.avatars.keys)
        let from = self.storey
        self.storey = storey
        self.fleet = fleet
        self.look = look
        self.clockOffset = clockOffset
        self.avatars = avatars
        agentsByID = Dictionary(fleet.agents.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
        modes = agentsByID.mapValues(OfficeLook.mode(of:))
        let key = Self.rosterKey(fleet, look) + "|\(storey.map { "\($0.index)/\($0.count)" } ?? "")"
        if key != rosterKey {
            rosterKey = key
            // Another storey: the old one slides away and fades as the new one arrives.
            let leaving = from.flatMap { f in storey.flatMap { $0.index != f.index ? snapshotFloor() : nil } }
            rebuild()
            if let leaving, let from, let storey { switchFloor(leaving, up: storey.index > from.index) }
            if !revealed, view != nil, action(forKey: "relayout") == nil {
                run(.sequence([.wait(forDuration: 0.1), .run { [weak self] in self?.settle() }]), withKey: "relayout")
            }
        }
        refresh(force: avatarsChanged)
    }

    /// The floor as drawn now, as a sprite to lay over the next one (nil when it is not shown yet).
    private func snapshotFloor() -> SKSpriteNode? {
        guard revealed, let view, let plan, let texture = view.texture(from: world, crop: CGRect(origin: .zero, size: plan.size)) else { return nil }
        let sprite = SKSpriteNode(texture: texture, size: plan.size)
        sprite.anchorPoint = .zero
        sprite.zPosition = 1000
        return sprite
    }

    /// Going up, the old storey sinks away and the new one comes down into place (going down, the
    /// other way round), crossfading. With Reduce Motion they only crossfade.
    private func switchFloor(_ leaving: SKSpriteNode, up: Bool) {
        let d = reduceMotion ? 0 : (plan?.size.height ?? 600) * 0.06
        let time: TimeInterval = reduceMotion ? 0.2 : 0.45
        addChild(leaving)
        let out = SKAction.group([.moveBy(x: 0, y: up ? -d : d, duration: time), .fadeOut(withDuration: time)])
        out.timingMode = .easeInEaseOut
        leaving.run(.sequence([out, .removeFromParent()]))
        world.removeAction(forKey: "storey")
        world.position = CGPoint(x: 0, y: up ? d : -d)
        world.alpha = 0
        let into = SKAction.group([.move(to: .zero, duration: time), .fadeIn(withDuration: time)])
        into.timingMode = .easeInEaseOut
        world.run(into, withKey: "storey")
    }

    /// Everything the building texture and the nodes' make-up depend on.
    private static func rosterKey(_ f: Fleet, _ look: OfficeLook) -> String {
        let units = f.units.map { "\($0.id):\($0.name):\($0.description ?? "")" }.joined(separator: ",")
        let agents = f.agents.map { a in
            let d = look.desk(for: a), s = look.sprite(for: a)
            return [a.id, a.unit, a.name, d.apps.joined(separator: "+"), d.props.joined(separator: "+"), d.side,
                    s.skin, s.hair, s.hairStyle, s.shirt, s.pants, s.accessory].joined(separator: ":")
        }.joined(separator: ",")
        let inst = look.instance.map { i in "\(i.name)|\(i.org)|\(i.clocks.map { [$0.city, $0.tz] })|\(i.units.keys.sorted().map { "\($0)=\(i.units[$0]!)" })" } ?? ""
        return "\(units)|\(agents)|\(f.robot != nil)|\(inst)"
    }

    var serverNow: Int64 { Int64(Date().timeIntervalSince1970 * 1000) + clockOffset }

    /// Floor (y down) → scene (y up).
    private func sp(_ p: CGPoint) -> CGPoint { CGPoint(x: p.x, y: (plan?.size.height ?? 0) - p.y) }

    private func studioDepthZ(y: CGFloat, plan: FloorPlan) -> CGFloat {
        OfficeZ.depth.lowerBound + min(max(y / max(1, plan.size.height), 0), 1) * (OfficeZ.depth.upperBound - OfficeZ.depth.lowerBound)
    }


    // MARK: Building the floor

    private func rebuild(keeping existingPlan: FloorPlan? = nil) {
        guard let fleet else { return }
        world.removeAllChildren()
        people = [:]; chairs = [:]; chairBacks = [:]; chairState = [:]; screens = [:]; stickies = [:]; tags = [:]; tagKeys = [:]
        bubbles = [:]; reviewMarkers = [:]; alertMarkers = [:]; conduits = [:]; deskLights = [:]; monitorRects = [:]; robot = nil; coreLEDs = []; slots = []; blades = []; clocks = []
        roomTiles = []; vacantRings = [:]
        if existingPlan == nil {
            hovered = nil
            playback.reset()
        }
        trails.removeAll()
        studioWash = nil
        studioGlass = nil
        studioGrade = nil
        washHour = nil
        steam = nil
        rackHalo = nil
        callout = nil

        let clockList = look.instance?.clocks ?? []
        let aspect = size.width > 0 && size.height > 0 ? size.width / size.height : nil
        let plan = existingPlan ?? FloorPlan(units: fleet.units, agents: fleet.agents, look: look, clocks: clockList.map(\.city),
                                             fitting: aspect, shapes: style.shapes, wallReserve: style.wallReserve,
                                             racksAtBackWall: style.racksAtBackWall, storey: storey)
        self.plan = plan
        let byID = agentsByID
        let groupName = fleet.units.first { $0.id == "group" }?.name ?? "Commons"

        let input = BuildingArt.Input(plan: plan, look: look, agents: byID, groupName: groupName)
        let texture = switch style {
        case .studio, .studio3D: StudioArt.texture(input)
        case .blueprint: BlueprintArt.texture(input)
        case .classic: BuildingArt.texture(input)
        }
        let building = SKSpriteNode(texture: texture, size: plan.size)
        building.anchorPoint = .zero
        world.addChild(building)

        if style == .classic {
            let layer = daylight.flatMap { $0.matches(plan) ? $0 : nil } ?? DaylightLayer(plan: plan)
            daylight = layer
            world.addChild(layer)
            let steam = EspressoSteam(), halo = RackHalo()
            self.steam = steam
            rackHalo = halo
            steam.position = sp(CGPoint(x: plan.espresso.midX, y: plan.espresso.minY))
            halo.position = sp(CGPoint(x: plan.coreRack.midX, y: plan.coreRack.midY))
            world.addChild(steam)
            if plan.hasServerRoom { world.addChild(halo) }
        } else {
            daylight = nil
            if style == .studio {
                let wash = SKNode()
                wash.zPosition = OfficeZ.daylight
                studioWash = wash
                world.addChild(wash)
                let glassRect = StudioArt.glassRect(plan: plan)
                let glass = SKSpriteNode(texture: StudioArt.glassOverlayTexture(plan: plan), size: glassRect.size)
                glass.position = sp(CGPoint(x: glassRect.midX, y: glassRect.midY))
                glass.zPosition = studioDepthZ(y: plan.server.maxY, plan: plan)
                if plan.hasServerRoom {
                    studioGlass = glass
                    world.addChild(glass)
                }
                let grade = SKSpriteNode(color: .white, size: plan.size)
                grade.anchorPoint = .zero
                grade.blendMode = .multiply
                grade.zPosition = OfficeZ.grade
                grade.isHidden = true
                studioGrade = grade
                world.addChild(grade)
            }
        }

        for ws in plan.workstations {
            let hit = SKSpriteNode(color: .clear, size: CGSize(width: ws.rect.width, height: ws.rect.height - 20))
            hit.position = sp(CGPoint(x: ws.rect.midX, y: ws.rect.midY - 10))
            hit.zPosition = OfficeZ.deskHit
            hit.name = ws.agent.map { "desk:\($0)" } ?? "vacant:\(ws.unit)"
            world.addChild(hit)
            if style != .blueprint {
                let texture = style == .studio ? StudioFurnitureArt.chairTexture : FurnitureArt.chairTexture
                let chair = SKSpriteNode(texture: texture, size: CGSize(width: 48, height: style == .studio ? 50 : 46))
                chair.position = sp(ws.seat)
                chair.zPosition = style == .studio ? studioDepthZ(y: ws.seat.y - 1, plan: plan) : OfficeZ.chair
                if let id = ws.agent {
                    chairs[id] = chair
                    if style == .studio {
                        // Three floor points in front of the sitter (the chair sorts one behind).
                        let back = SKSpriteNode(texture: StudioFurnitureArt.chairBackrestBehind, size: chair.size)
                        back.zPosition = studioDepthZ(y: ws.seat.y + 3, plan: plan) - studioDepthZ(y: ws.seat.y - 1, plan: plan)
                        back.isHidden = true
                        chair.addChild(back)
                        chairBacks[id] = back
                    }
                } else {
                    chair.alpha = 0.6
                    chair.position.y += 6
                }
                world.addChild(chair)
            }
            if ws.agent == nil {
                let ring = SKShapeNode(rect: CGRect(x: -hit.size.width / 2, y: -hit.size.height / 2, width: hit.size.width, height: hit.size.height).insetBy(dx: 6, dy: 4), cornerRadius: 10)
                ring.position = hit.position
                ring.strokeColor = Art.nsColor(style == .blueprint ? "#334155" : "#e8eef5", 0.7)
                ring.lineWidth = 2
                ring.zPosition = OfficeZ.selection
                ring.isHidden = true
                world.addChild(ring)
                vacantRings[ws.unit, default: []].append(ring)
            }
            guard let id = ws.agent, let agent = byID[id] else { continue }
            let desk = look.desk(for: agent)
            let hue = look.hue(unit: agent.unit)
            screens[id] = OfficeGeometry.monitors(ws, count: desk.apps.count).enumerated().compactMap { i, m in
                let position = sp(CGPoint(x: m.rect.midX, y: m.rect.midY))
                let bezel = CGRect(x: -m.rect.width / 2, y: -m.rect.height / 2, width: m.rect.width, height: m.rect.height)
                    .applying(CGAffineTransform(rotationAngle: -m.angle))
                    .offsetBy(dx: position.x, dy: position.y)
                monitorRects[ws.office ?? "group", default: []].append(bezel)
                guard style != .blueprint else { return nil }
                let inner = m.rect.insetBy(dx: 3, dy: 3)
                let node = ScreenNode(app: desk.apps[i], size: inner.size, hue: hue)
                node.position = position
                node.zRotation = -m.angle
                node.zPosition = OfficeZ.fixture
                world.addChild(node)
                return node
            }
            if style != .blueprint {
                let light = DeskLightNode(hue: hue)
                light.position = sp(CGPoint(x: ws.rect.midX, y: ws.rect.minY + 36))
                deskLights[id] = light
                world.addChild(light)
                let sticky = SKSpriteNode(texture: LabelArt.sticky())
                sticky.size = sticky.texture!.size().applying(CGAffineTransform(scaleX: 1 / Art.scale, y: 1 / Art.scale))
                sticky.position = sp(CGPoint(x: ws.rect.minX + 78, y: ws.rect.minY + 26))
                sticky.zRotation = 4 * .pi / 180
                sticky.zPosition = OfficeZ.sticky
                sticky.isHidden = true
                world.addChild(sticky)
                stickies[id] = sticky
            }

            let person: SKNode = style == .blueprint ? BlueprintTokenNode(agentID: id) : PersonNode(agentID: id, sprite: look.sprite(for: agent))
            // A figure's own layers fit inside one floor point of depth, so it sorts as a whole.
            if style == .studio { (person as? PersonNode)?.compressLayers(into: 1 / max(1, plan.size.height)) }
            person.zPosition = style == .studio ? studioDepthZ(y: ws.seat.y, plan: plan) : OfficeZ.seated
            person.position = sp(ws.seat)
            person.isAccessibilityElement = true
            person.accessibilityRole = NSAccessibility.Role.button.rawValue
            world.addChild(person)
            people[id] = person
            for (dict, z) in [(\OfficeScene.tags, OfficeZ.tag), (\OfficeScene.bubbles, OfficeZ.bubble), (\OfficeScene.reviewMarkers, OfficeZ.marker), (\OfficeScene.alertMarkers, OfficeZ.marker)] {
                let n = SKSpriteNode()
                n.zPosition = z
                n.isHidden = true
                world.addChild(n)
                self[keyPath: dict][id] = n
            }
            tags[id]?.anchorPoint = CGPoint(x: 0.5, y: 1)
            tags[id]?.name = "tag:\(id)"
            bubbles[id]?.anchorPoint = CGPoint(x: 0, y: 1)
            reviewMarkers[id]?.anchorPoint = CGPoint(x: 0, y: 1)
            alertMarkers[id]?.anchorPoint = CGPoint(x: 1, y: 1)
        }

        buildRacks(plan, agents: fleet.agents.count)
        if style == .blueprint, plan.hasServerRoom {  // the core's telemetry, by its rack
            let c = SKSpriteNode()
            c.anchorPoint = CGPoint(x: 0, y: 0.5)
            c.position = sp(BlueprintArt.calloutPoint(plan))
            c.zPosition = OfficeZ.fixture
            world.addChild(c)
            callout = c
        }
        for (i, rect) in plan.clocks.enumerated() where i < clockList.count {
            let n = SKSpriteNode()
            n.size = rect.size
            n.position = sp(CGPoint(x: rect.midX, y: rect.midY))
            n.zPosition = OfficeZ.fixture
            world.addChild(n)
            clocks.append((n, clockList[i], rect))
        }
        lastSecond = 0
        if fleet.robot != nil {
            let r = RobotNode()
            r.setStyle(style)
            // In Studio the body sorts with the other figures; its note has its own Z offset.
            r.zPosition = style == .studio ? studioDepthZ(y: plan.dock.y, plan: plan) : OfficeZ.robot
            r.position = sp(plan.dock)
            world.addChild(r)
            robot = r
        }
        buildRoomTiles(plan, groupName: groupName)
        labelScale = 0  // new labels: size them for the camera again
        placeCamera()
        showSelection()
    }

    /// One tile per room with a scrim under it, shown from far away; the lobby too when people sit there.
    private func buildRoomTiles(_ plan: FloorPlan, groupName: String) {
        var rooms = plan.offices.map { (unit: $0.unit.id, rect: $0.rect) }
        if plan.workstations.contains(where: { $0.office == nil && $0.agent != nil }) { rooms.append((unit: "group", rect: plan.lobby)) }
        for room in rooms {
            let scrimColor = switch style {
            case .blueprint: BlueprintArt.paperColor
            case .studio, .studio3D: StudioArt.wallColor
            case .classic: "#0b1117"
            }
            let scrim = SKSpriteNode(color: Art.nsColor(scrimColor, 0.5), size: room.rect.size)
            scrim.position = sp(CGPoint(x: room.rect.midX, y: room.rect.midY))
            scrim.zPosition = OfficeZ.scrim
            scrim.isHidden = true
            world.addChild(scrim)
            let tile = SKSpriteNode()
            tile.position = scrim.position
            tile.zPosition = OfficeZ.tile
            tile.isHidden = true
            tile.isAccessibilityElement = true
            tile.accessibilityRole = NSAccessibility.Role.button.rawValue
            world.addChild(tile)
            roomTiles.append((room.unit, room.rect, scrim, tile))
        }
    }

    /// The people of a room (`group`: whoever sits in the lobby).
    private func members(of unit: String) -> [FleetAgent] {
        guard let fleet, let plan else { return [] }
        // by the plan's rooms: a unit head's desk is in their own office, not the unit's
        if unit != "group" { return fleet.agents.filter { plan.workstation(of: $0.id)?.office == unit } }
        return fleet.agents.filter { plan.workstation(of: $0.id)?.office == nil }
    }

    private static let ledTexture: SKTexture = Art.texture(CGSize(width: 8, height: 8)) { ctx in
        ctx.setShadow(offset: .zero, blur: 3, color: .white)
        Art.circle(ctx, CGPoint(x: 4, y: 4), 1.8, .white)
    }

    private func buildRacks(_ plan: FloorPlan, agents: Int) {
        for rack in plan.racks {
            if rack.kind == .core {
                let hit = SKSpriteNode(color: .clear, size: rack.rect.size)
                hit.position = sp(CGPoint(x: rack.rect.midX, y: rack.rect.midY))
                hit.zPosition = OfficeZ.rackHit
                hit.name = "rack"
                world.addChild(hit)
                rackHighlight = SKShapeNode(rect: CGRect(origin: .zero, size: rack.rect.size.applying(.init(scaleX: 1, y: 1))).insetBy(dx: -4, dy: -4), cornerRadius: 9)
                rackHighlight.position = sp(CGPoint(x: rack.rect.minX, y: rack.rect.maxY))
                rackHighlight.strokeColor = Art.nsColor(style == .blueprint ? "#334155" : "#e8eef5", 0.7)
                rackHighlight.lineWidth = 2
                rackHighlight.zPosition = OfficeZ.selection
                rackHighlight.isHidden = true
                world.addChild(rackHighlight)
                rackSub.anchorPoint = CGPoint(x: 0.5, y: 1)
                rackSub.position = sp(CGPoint(x: rack.rect.midX, y: OfficeGeometry.rackLabelY(rack) + 15))
                rackSub.zPosition = OfficeZ.fixture
                world.addChild(rackSub)
            }
            guard style != .blueprint else { continue }
            for unit in OfficeGeometry.rackUnits(rack) {
                for (i, p) in OfficeGeometry.leds(unit, core: rack.kind == .core).enumerated() {
                    let led = SKSpriteNode(texture: Self.ledTexture, size: CGSize(width: rack.kind == .core ? 9 : 7, height: rack.kind == .core ? 9 : 7))
                    led.position = sp(p)
                    led.zPosition = OfficeZ.fixture
                    led.colorBlendFactor = 1
                    switch rack.kind {
                    case .ups:
                        led.color = Art.nsColor("#60a5fa")
                        led.alpha = 0.8
                    case .net:
                        led.color = Art.nsColor(i == 1 ? OfficePalette.warn : OfficePalette.ok)
                    case .core:
                        led.color = Art.nsColor(OfficePalette.ok)
                        coreLEDs.append(led)
                    case .fleet:
                        break
                    }
                    if rack.kind != .ups, !reduceMotion {
                        let period = i == 2 ? 1.7 : (i == 0 ? 3.1 : 2.4)
                        let blink = SKAction.sequence([.fadeAlpha(to: 0.25, duration: 0), .wait(forDuration: period * 0.4),
                                                       .fadeAlpha(to: 1, duration: 0), .wait(forDuration: period * 0.3),
                                                       .fadeAlpha(to: 0.45, duration: 0), .wait(forDuration: period * 0.3)])
                        led.run(.sequence([.wait(forDuration: Double(OfficeLook.hash("\(unit.minY)-\(i)") % 100) / 100 * period), .repeatForever(blink)]))
                    }
                    world.addChild(led)
                }
            }
        }
        guard style != .blueprint else { return }
        let crac = OfficeGeometry.crac(plan)
        let fan = SKSpriteNode(texture: Self.fanTexture, size: CGSize(width: 20, height: 20))
        fan.position = sp(CGPoint(x: crac.midX, y: crac.midY))
        fan.zPosition = OfficeZ.fixture
        if !reduceMotion { fan.run(.repeatForever(.rotate(byAngle: -2 * .pi, duration: 1.2))) }
        world.addChild(fan)
    }

    private static let fanTexture: SKTexture = Art.texture(CGSize(width: 20, height: 20)) { ctx in
        let c = CGPoint(x: 10, y: 10)
        for i in 0..<6 {
            ctx.setFillColor(Art.color(i % 2 == 0 ? "#475569" : "#94a3b8"))
            ctx.move(to: c)
            ctx.addArc(center: c, radius: 10, startAngle: CGFloat(i) * .pi / 3, endAngle: CGFloat(i + 1) * .pi / 3, clockwise: false)
            ctx.fillPath()
        }
    }

    // MARK: Refreshing from the fleet

    private func refresh(force: Bool = false) {
        guard let fleet, let plan else { return }
        let labels: any OfficeOverlayArt.Type = style == .blueprint ? BlueprintLabelArt.self : LabelArt.self
        let gw = fleet.gateway
        let now = serverNow
        for a in fleet.agents {
            let mode = modes[a.id] ?? .unknown
            deskLights[a.id]?.update(mode, still: reduceMotion)
            for s in screens[a.id] ?? [] { s.set(mode, still: reduceMotion) }
            updateTag(a, mode: mode, now: now, force: force)
            let r = a.toReview
            // From far away the room's tile carries the counts: no markers or bubbles over it.
            let far = detail == .far
            if let m = reviewMarkers[a.id] {
                m.isHidden = r == 0 || far
                if r > 0 { setTexture(m, labels.marker("\(r)", alert: false)) }
            }
            if let m = alertMarkers[a.id] {
                m.isHidden = !mode.needsAttention || far
                if mode.needsAttention { setTexture(m, labels.marker("!", alert: true)) }
            }
            if let b = bubbles[a.id] {
                b.isHidden = mode != .busy || far
                if mode == .busy { setTexture(b, labels.bubble(OfficeLook.workLabel(a), thinking: (gw.active?[a.id] ?? 0) > 0)) }
            }
            people[a.id]?.alpha = mode == .unknown ? 0.55 : 1
            people[a.id]?.accessibilityLabel = "\(a.name), \(OfficeLook.statusText(a, serverNow: now))"
        }
        // The core rack: its colour says the plan's state; slots say calls in flight.
        let planState = OfficeLook.plan(fleet)
        // Nobody on the plan: the rack is just on, in its room's green.
        let rackColor = planState == .unused ? OfficePalette.ok : planState.color
        for led in coreLEDs { led.color = Art.nsColor(rackColor) }
        let sub: String
        switch planState {
        case .limited(let until?):
            sub = "plan limit · \(Date(timeIntervalSince1970: Double(until) / 1000).formatted(date: .omitted, time: .shortened))"
        case .limited: sub = "plan limit"
        case .online: sub = "Using ChatGPT plan"
        case .signedOut: sub = "not signed in"
        case .unused: sub = "online"
        }
        if let core = plan.racks.first(where: { $0.kind == .core }) {
            setTexture(rackSub, labels.rackSub(sub, color: rackColor, width: core.rect.width + 20))
            if slots.count != gw.concurrency {
                slots.forEach { $0.removeFromParent() }
                slots = OfficeGeometry.slots(core, count: gw.concurrency).map { r in
                    let n = SKSpriteNode(color: Art.nsColor("#233140"), size: r.size)
                    n.position = sp(CGPoint(x: r.midX, y: r.midY))
                    n.zPosition = OfficeZ.fixture
                    world.addChild(n)
                    return n
                }
            }
            for (i, s) in slots.enumerated() { s.color = Art.nsColor(i < gw.inflight ? OfficePalette.busy : "#233140") }
        }
        if let fleetRack = plan.racks.first(where: { $0.kind == .fleet }) {
            let rects = OfficeGeometry.blades(fleetRack, count: fleet.agents.count)
            if blades.count != rects.count {
                blades.forEach { $0.removeFromParent() }
                blades = rects.map { r in
                    let n = SKSpriteNode()
                    n.size = r.size
                    n.position = sp(CGPoint(x: r.midX, y: r.midY))
                    n.zPosition = OfficeZ.fixture
                    world.addChild(n)
                    return n
                }
            }
            for (i, a) in fleet.agents.enumerated() where i < blades.count {
                blades[i].texture = labels.blade(a.id, color: (modes[a.id] ?? .unknown).color, size: rects[i].size)
            }
        }
        if let callout {
            let linked = fleet.agents.filter { (gw.active?[$0.id] ?? 0) > 0 }.count
            setTexture(callout, BlueprintLabelArt.callout(["SWARM CORE", "ACTIVE LINKS \(gw.inflight)/\(gw.concurrency)",
                                                           linked == 1 ? "1 AGENT ON THE LINE" : "\(linked) AGENTS ON THE LINE"]))
        }
        rackHalo?.update(active: gw.inflight > 0, still: reduceMotion)
        steam?.update(still: reduceMotion)
        updateDaylight(now: now, plan: plan)
        for a in fleet.agents {
            guard (gw.active?[a.id] ?? 0) > 0, let ws = plan.workstation(of: a.id) else {
                conduits.removeValue(forKey: a.id)?.removeFromParent()
                continue
            }
            if style == .blueprint {
                if conduits[a.id] == nil {
                    let link = BlueprintConduit.makeNode(plan: plan, to: ws, floorHeight: plan.size.height, still: reduceMotion)
                    link.zPosition = OfficeZ.link
                    world.addChild(link)
                    conduits[a.id] = link
                }
                continue
            }
            guard let screen = screens[a.id]?.first else { continue }
            if conduits[a.id] == nil {
                let room = plan.office(plan.workstation(of: a.id)?.office)
                let side = room?.side ?? (screen.position.x < plan.lobby.midX ? .left : .right)
                guard let lane = plan.halls[side], let door = room?.door ?? plan.lobbyDoors[side] else { continue }
                // From the core rack; above the ground floor, up the stairs.
                let source = plan.hasServerRoom ? plan.coreRack : plan.stairs ?? plan.lobby
                let start = sp(CGPoint(x: source.midX, y: source.midY))
                let entry = sp(CGPoint(x: lane.midX, y: door.midY))
                let end = screen.position
                let aisleY = sp(CGPoint(x: 0, y: plan.hasServerRoom ? plan.coreRack.maxY + 12 : source.minY - 12)).y
                let points = [start, CGPoint(x: start.x, y: aisleY), CGPoint(x: lane.midX, y: aisleY), entry,
                              CGPoint(x: end.x, y: entry.y), end]
                let conduit = ConduitNode(points: points, hue: look.hue(unit: a.unit), studio: style == .studio)
                world.addChild(conduit)
                conduits[a.id] = conduit
            }
            (conduits[a.id] as? ConduitNode)?.update(still: reduceMotion)
        }
        for room in roomTiles {
            room.scrim.isHidden = detail != .far
            room.tile.isHidden = detail != .far
            let unit = fleet.units.first { $0.id == room.unit } ?? plan.offices.first { $0.id == room.unit }?.unit
            let name = look.shortName(unit?.name ?? room.unit)
            let summary = RoomSummary(members(of: room.unit))
            room.tile.accessibilityLabel = "\(name): \(summary.words)"
            if detail == .far {
                let hue = look.hue(unit: room.unit)
                setTexture(room.tile, style == .studio ? LabelArt.room(name: name, hue: hue, summary: summary, light: true)
                                                       : labels.room(name: name, hue: hue, summary: summary))
            }
        }
        showSelection()
    }

    /// A label's texture at its drawn size; the node's own scale (the camera's distance) is kept.
    private func setTexture(_ node: SKSpriteNode, _ t: SKTexture) {
        guard node.texture !== t else { return }
        let sx = node.xScale, sy = node.yScale
        node.setScale(1)
        node.texture = t
        node.size = t.size().applying(CGAffineTransform(scaleX: 1 / Art.scale, y: 1 / Art.scale))
        node.xScale = sx
        node.yScale = sy
    }

    private func updateTag(_ a: FleetAgent, mode: OfficeMode, now: Int64, force: Bool) {
        guard let node = tags[a.id] else { return }
        let status = OfficeLook.statusText(a, serverNow: now)
        // Close up, or under the pointer: one line. Further out it stacks, so it can grow.
        let stacked = detail != .near && hovered != a.id
        let focused = hovered == a.id || selection == .agent(a.id)
        let key = "\(status)|\(mode.color)|\(avatars[a.id] != nil)|\(stacked)|\(focused)"
        guard force || tagKeys[a.id] != key else { return }
        tagKeys[a.id] = key
        setTexture(node, style == .blueprint
                   ? (focused ? BlueprintLabelArt.tag(name: a.name, status: status, ring: mode.color, stacked: stacked)
                              : BlueprintLabelArt.caption(name: a.name, ring: mode.color))
                   : LabelArt.tag(name: a.name, status: status, ring: mode.color, hue: look.hue(unit: a.unit), avatar: avatars[a.id],
                                  stacked: stacked, light: style == .studio))
        node.isHidden = false
    }

    // MARK: Every frame

    override func update(_ currentTime: TimeInterval) {
        guard let fleet, let plan else { return }
        let now = serverNow
        for a in fleet.agents {
            guard let person = people[a.id], let frame = playback.frame(for: a, plan: plan, now: now) else { continue }
            person.position = sp(frame.point)
            if let figure = person as? PersonNode {
                figure.apply(frame, reduceMotion: reduceMotion)
            } else {
                person.isHidden = frame.away
                updateTrail(id: a.id, frame: frame, plan: plan, now: now)
            }
            person.zPosition = style == .studio ? studioDepthZ(y: frame.point.y, plan: plan) : (frame.walking || !frame.pose.seated ? OfficeZ.standing : OfficeZ.seated)
            let p = frame.point
            // Off shift there is nobody to name; a container that died keeps its tag and its `!`.
            let down = modes[a.id] == .down
            if let t = tags[a.id] {
                let raw = sp(CGPoint(x: p.x, y: p.y + 24))
                let halfW = t.frame.width / 2
                let x = min(max(raw.x, min(halfW + 6, plan.size.width / 2)), max(plan.size.width - halfW - 6, plan.size.width / 2))
                let y = max(raw.y, min(t.frame.height + 6, plan.size.height - 6))
                t.position = CGPoint(x: x, y: y)
                // From far away only the one under the pointer, or the selected one, is named.
                let named = detail != .far || hovered == a.id || selection == .agent(a.id)
                t.isHidden = (frame.away && !down) || !named
                // Over a far room's scrim when it is the one being looked at.
                t.zPosition = hovered == a.id || selection == .agent(a.id) ? OfficeZ.focused : OfficeZ.tag
            }
            if let bubble = bubbles[a.id], !bubble.isHidden {
                placeBubble(bubble, at: p, plan: plan)
            }
            followMarkers(a.id, p, time: currentTime)
            if frame.away { bubbles[a.id]?.isHidden = true }
            stickies[a.id]?.isHidden = !frame.away || down
            moveChair(a.id, frame)
            if style == .studio, let chair = chairs[a.id], let ws = plan.workstation(of: a.id) {
                let sitting = frame.pose.seated && !frame.away
                let y = sitting ? ws.seat.y : plan.size.height - chair.position.y
                chair.zPosition = studioDepthZ(y: y - 1, plan: plan)
                // Someone in it faces the desk: the chair is seen from behind, its back over them.
                let texture = sitting ? StudioFurnitureArt.chairSeatBehind : StudioFurnitureArt.chairTexture
                if chair.texture !== texture { chair.texture = texture }
                chairBacks[a.id]?.isHidden = !sitting
            }
        }
        separateTags()
        if let robot, let r = fleet.robot {
            let f = playback.robotFrame(r, plan: plan, now: now)
            robot.position = sp(f.point)
            if style == .studio { robot.zPosition = studioDepthZ(y: f.point.y, plan: plan) }
            robot.apply(f, note: noteText(r.note), still: reduceMotion)
        }
        let second = Int(Date().timeIntervalSince1970)
        if second != lastSecond {
            lastSecond = second
            updateDaylight(now: now, plan: plan)
            tickClocks(now: now)
            if second % 15 == 0 {
                for a in fleet.agents { updateTag(a, mode: modes[a.id] ?? .unknown, now: now, force: false) }
            }
        }
    }

    /// Tags that would overlap push the lower one down (in floor terms) until they clear, so two
    /// people side by side stay readable. Cheap: a handful of tags, sorted once per frame.
    private func separateTags() {
        let shown = tags.values.filter { !$0.isHidden }.sorted { $0.position.y > $1.position.y }
        guard shown.count > 1 else { return }
        var placed: [CGRect] = []
        let floor = CGRect(origin: .zero, size: plan?.size ?? size).insetBy(dx: 4, dy: 4)
        for tag in shown {
            var frame = tag.frame
            for _ in 0..<4 {
                guard let hit = placed.first(where: { $0.insetBy(dx: 2, dy: 1).intersects(frame) }) else { break }
                // The smallest step clear of the one it hits that stays on the floor: below, above,
                // or (side by side) to the right or left.
                let steps = [CGVector(dx: 0, dy: hit.minY - 2 - frame.maxY), CGVector(dx: 0, dy: hit.maxY + 2 - frame.minY),
                             CGVector(dx: hit.maxX + 2 - frame.minX, dy: 0), CGVector(dx: hit.minX - 2 - frame.maxX, dy: 0)]
                guard let step = steps.filter({ floor.contains(frame.offsetBy(dx: $0.dx, dy: $0.dy)) })
                    .min(by: { hypot($0.dx, $0.dy) < hypot($1.dx, $1.dy) }) else { break }
                tag.position.x += step.dx
                tag.position.y += step.dy
                frame = frame.offsetBy(dx: step.dx, dy: step.dy)
            }
            placed.append(frame)
        }
    }

    /// Blueprint's dashed "went from here" line, from the seat along the route walked (through doors
    /// and halls). Without a known route it is a short arc, drawn only inside the person's own room
    /// (a straight arc would cut through walls). Redrawn every few points of movement, not every frame.
    private func updateTrail(id: String, frame: PersonFrame, plan: FloorPlan, now: Int64) {
        guard let ws = plan.workstation(of: id), !frame.away,
              hypot(frame.point.x - ws.seat.x, frame.point.y - ws.seat.y) > 18 else {
            trails.removeValue(forKey: id)?.node.removeFromParent()
            return
        }
        // Along the way actually walked (doors and halls) when playback knows it; else, still in
        // the person's own room, the short arc.
        let route = playback.trail(for: id, now: now)
        guard route != nil || (plan.office(ws.office)?.rect ?? plan.lobby).contains(frame.point) else {
            trails.removeValue(forKey: id)?.node.removeFromParent()
            return
        }
        if let old = trails[id] {
            guard hypot(old.end.x - frame.point.x, old.end.y - frame.point.y) >= 6 else { return }
            old.node.removeFromParent()
        }
        let trail = route.map { BlueprintConduit.makeTrail(along: $0, floorHeight: plan.size.height) }
            ?? BlueprintConduit.makeTrail(from: ws.seat, to: frame.point, floorHeight: plan.size.height)
        trail.zPosition = OfficeZ.trail
        world.addChild(trail)
        trails[id] = (frame.point, trail)
    }

    private func updateDaylight(now: Int64, plan: FloorPlan) {
        let zone = look.instance?.clocks.first?.tz
        daylight?.update(now: now, zone: zone, still: reduceMotion)
        guard let studioWash else { return }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = zone.flatMap(TimeZone.init(identifier:)) ?? .current
        var hour = calendar.component(.hour, from: Date(timeIntervalSince1970: Double(now) / 1000))
        #if DEBUG
        // A visual check of Studio's light at any hour: STORMO_OFFICE_HOUR=21.
        if let forced = ProcessInfo.processInfo.environment["STORMO_OFFICE_HOUR"].flatMap(Int.init) { hour = forced }
        #endif
        if hour != washHour {
            studioWash.removeAllChildren()
            for patch in StudioArt.daylight(plan: plan, hour: hour) {
                let sprite = SKSpriteNode(texture: patch.texture, size: patch.rect.size)
                sprite.position = sp(CGPoint(x: patch.rect.midX, y: patch.rect.midY))
                studioWash.addChild(sprite)
            }
            washHour = hour
            if let grade = studioGrade {
                // Multiply colours: deep blue night, amber at the ends of the day, nothing by day.
                let tint: String? = switch hour {
                case 20..<24, 0..<5: "#7d86a8"
                case 19, 5: "#a39aa8"
                case 6, 18: "#efd8bd"
                default: nil
                }
                grade.isHidden = tint == nil
                if let tint { grade.color = Art.nsColor(tint) }
            }
        }
    }

    private func placeBubble(_ bubble: SKSpriteNode, at point: CGPoint, plan: FloorPlan) {
        let office = plan.offices.first { $0.rect.contains(point) }
        let room = office?.rect ?? CGRect(origin: .zero, size: plan.size)
        if let texture = bubble.texture {
            let naturalWidth = texture.size().width / Art.scale
            let scale = min(labelScale, (room.width - 16) / max(1, naturalWidth))
            if bubble.xScale != scale { bubble.setScale(scale) }
        }
        let width = bubble.frame.width, height = bubble.frame.height
        let x = min(max(point.x + 9, room.minX + 8), room.maxX - 8 - width)
        let wallHeight = style == .studio ? (office.map { StudioArt.wallHeight(for: $0, plan: plan) } ?? StudioArt.wallFaceHeight) : FloorPlan.wallFaceHeight
        let top = sp(CGPoint(x: x, y: room.minY + wallHeight + 4)).y
        let bottom = sp(CGPoint(x: x, y: room.maxY)).y + height
        let preferred = min(top, max(bottom, sp(point).y + 50))
        let monitors = monitorRects[office?.unit.id ?? "group"] ?? []
        func fits(_ y: CGFloat) -> Bool {
            let frame = CGRect(x: x, y: y - height, width: width, height: height)
            return !monitors.contains { $0.intersects(frame) }
        }
        var y = preferred
        if !fits(y) {
            let edges = monitors.flatMap { [$0.maxY + height + 2, $0.minY - 2] }
            y = edges.filter { $0 >= bottom && $0 <= top && fits($0) }
                .min { abs($0 - preferred) < abs($1 - preferred) } ?? preferred
        }
        bubble.position = CGPoint(x: x, y: y)
    }

    /// Markers ride above the person's head, bobbing gently (1.8 s).
    private func followMarkers(_ id: String, _ p: CGPoint, time: TimeInterval) {
        let base = sp(CGPoint(x: p.x, y: p.y - 46))
        let bob = reduceMotion ? 0 : 1.5 * (1 - cos(time * 2 * .pi / 1.8))
        let maxX = max(6, (plan?.size.width ?? .greatestFiniteMagnitude) - 6)
        if let review = reviewMarkers[id] {
            let maxLeft = max(6, maxX - review.frame.width)
            review.position = CGPoint(x: min(max(base.x - 35, 6), maxLeft), y: base.y + bob)
        }
        if let alert = alertMarkers[id] {
            let minRight = min(maxX, 6 + alert.frame.width)
            alert.position = CGPoint(x: min(max(base.x + 35, minRight), maxX), y: base.y + bob)
        }
    }

    private func moveChair(_ id: String, _ f: PersonFrame) {
        guard let chair = chairs[id], let seat = plan?.workstation(of: id)?.seat else { return }
        let state = f.away ? "away" : f.pose == .sitRelax ? "relax" : f.pose.seated ? "seated" : "empty"
        guard state != chairState[id] else { return }
        let first = chairState[id] == nil
        chairState[id] = state
        var p = sp(seat), angle: CGFloat = 0
        switch state {
        case "away": p.y += 6
        case "relax": p.y -= 3; angle = -7 * .pi / 180
        case "empty": p.x -= 7; p.y -= 8; angle = 12 * .pi / 180
        default: break
        }
        chair.removeAllActions()
        if first || reduceMotion {
            chair.position = p
            chair.zRotation = angle
        } else {
            chair.run(.group([.move(to: p, duration: 0.5), .rotate(toAngle: angle, duration: 0.5, shortestUnitArc: true)]))
        }
    }

    private func tickClocks(now: Int64) {
        let date = Date(timeIntervalSince1970: Double(now) / 1000)
        for c in clocks {
            guard let tz = TimeZone(identifier: c.clock.tz) else { continue }
            var cal = Calendar(identifier: .gregorian)
            cal.timeZone = tz
            let h = cal.component(.hour, from: date), m = cal.component(.minute, from: date)
            let time = String(format: "%02d:%02d", h, m)
            let night = h < 7 || h >= 19
            if c.node.userData?["time"] as? String != time {
                c.node.userData = ["time": time]
                c.node.texture = style == .blueprint
                    ? BlueprintLabelArt.clock(city: c.clock.city, time: time, size: c.rect.size)
                    : LabelArt.clock(city: c.clock.city, time: time, night: night, colon: true, size: c.rect.size, studio: style == .studio)
            }
        }
    }

    private func noteText(_ n: RobotNote?) -> String {
        guard let n else { return "" }
        let name = agentsByID[n.agent]?.name ?? n.agent
        var parts: [String] = []
        if let c = n.changed {
            if c.learning > 0 { parts.append("\(c.learning) learning") }
            if c.state > 0 { parts.append("\(c.state) state") }
            if c.raw > 0 { parts.append("\(c.raw) conversation log\(c.raw == 1 ? "" : "s")") }
        }
        if let r = n.removed, r > 0 { parts.append("\(r) removed") }
        let what = n.reason == "shutdown" ? "shutdown nap" : (n.naps ?? 1) > 1 ? "\(n.naps!) naps" : "nap"
        return "\(name)'s \(what) · \(parts.isEmpty ? "no changes" : parts.joined(separator: ", "))"
    }

    // MARK: Selection and input

    private func showSelection() {
        for (id, p) in people {
            let on = selection == .agent(id)
            if let token = p as? BlueprintTokenNode, let agent = agentsByID[id] {
                token.configure(name: agent.name, avatar: avatars[id], mode: modes[id] ?? .unknown,
                                hue: look.hue(unit: agent.unit), selected: on)
            }
            (p as? PersonNode)?.setSelected(on, color: Art.nsColor((modes[id] ?? .unknown).color))
        }
        rackHighlight.isHidden = selection != .core
        for (unit, rings) in vacantRings { for r in rings { r.isHidden = selection != .vacant(unit) } }
        robot?.setSelected(selection == .robot)
    }

    /// The pointer moved: name whoever is under it. True when a click there does something.
    func hover(at point: CGPoint?) -> Bool {
        let h = point.flatMap(hit(at:))
        var id: String?
        if case .agent(let a)? = h { id = a }
        if id != hovered {
            let old = hovered
            hovered = id
            let now = serverNow
            for changed in [old, id].compactMap({ $0 }) {
                if let a = agentsByID[changed] { updateTag(a, mode: modes[changed] ?? .unknown, now: now, force: true) }
            }
        }
        if h != nil { return true }
        return detail == .far && point.map { room(at: $0) != nil } == true
    }

    /// The room a scene point is in.
    private func room(at point: CGPoint) -> CGRect? {
        guard let plan else { return nil }
        let p = CGPoint(x: point.x, y: plan.size.height - point.y)
        return roomTiles.first { $0.rect.contains(p) }?.rect
    }

    /// What is under a point in the scene.
    func hit(at point: CGPoint) -> OfficeSelection? {
        for node in nodes(at: point) {
            var n: SKNode? = node
            while let cur = n {
                if let name = cur.name {
                    if name.hasPrefix("agent:") { return .agent(String(name.dropFirst(6))) }
                    if name.hasPrefix("tag:") { return .agent(String(name.dropFirst(4))) }
                    if name == "robot" { return .robot }
                }
                n = cur.parent
            }
        }
        for node in nodes(at: point) {
            guard let name = node.name else { continue }
            if name.hasPrefix("desk:") { return .agent(String(name.dropFirst(5))) }
            if name.hasPrefix("vacant:") { return .vacant(String(name.dropFirst(7))) }
            if name == "rack" { return .core }
        }
        return nil
    }

    /// Set while a press that began on open floor drags it around.
    private var dragging = false
    private var pressOnFloor = false

    override func mouseDown(with event: NSEvent) {
        // Keys (arrows, Return, Escape) go to the floor once it has been clicked.
        if let view, view.window?.firstResponder !== view { view.window?.makeFirstResponder(view) }
        dragging = false
        pressOnFloor = hit(at: event.location(in: self)) == nil
    }

    /// A press on open floor drags the view; one on a thing stays a click.
    override func mouseDragged(with event: NSEvent) {
        guard pressOnFloor else { return }
        if !dragging, abs(event.deltaX) + abs(event.deltaY) < 1 { return }
        dragging = true
        NSCursor.closedHand.set()
        pan(dx: event.deltaX, dy: event.deltaY)
    }

    override func mouseUp(with event: NSEvent) {
        if dragging {
            dragging = false
            NSCursor.openHand.set()
            return
        }
        let p = event.location(in: self)
        let h = hit(at: p)
        if event.clickCount == 2 {
            // Twice on a person: what it has been doing (the first click already chose it, or let
            // it go: either way it is chosen now). Twice on open floor: the whole floor again.
            if case .agent(let id)? = h {
                selection = h
                onSelect(h)
                onOpen(id)
            } else if h == nil, event.timestamp - focusedAt > 0.6 {
                resetZoom()
            }
            return
        }
        // From far away a room is one thing: a click goes into it.
        if detail == .far, let room = room(at: p) {
            focusedAt = event.timestamp
            focus(on: room)
            return
        }
        selection = h == selection ? nil : h
        onSelect(selection)
    }

    override func keyDown(with event: NSEvent) {
        switch event.keyCode {
        case 53 where selection != nil:  // Escape: back to the overview
            selection = nil
            onSelect(nil)
        case 48: step(event.modifierFlags.contains(.shift) ? -1 : 1)  // Tab
        case 124, 125: step(1)  // right, down
        case 123, 126: step(-1)  // left, up
        case 36, 76:  // Return, Enter
            if case .agent(let id)? = selection { onOpen(id) } else { super.keyDown(with: event) }
        default: super.keyDown(with: event)
        }
    }

    /// The next (or previous) person, desk by desk through the rooms; kept in view when zoomed in.
    private func step(_ by: Int) {
        guard let plan else { return }
        let order = plan.workstations.compactMap(\.agent)
        guard !order.isEmpty else { return }
        var i = by > 0 ? 0 : order.count - 1
        if case .agent(let id)? = selection, let at = order.firstIndex(of: id) { i = (at + by + order.count) % order.count }
        selection = .agent(order[i])
        onSelect(selection)
        if lens.isZoomed, let seat = plan.workstation(of: order[i])?.seat {
            let p = sp(seat)
            panOffset = CGPoint(x: p.x - plan.size.width / 2, y: p.y - plan.size.height / 2)
            placeCamera()
        }
    }

    override func rightMouseDown(with event: NSEvent) {
        guard let view, case .agent(let id)? = hit(at: event.location(in: self)), let menu = menuForAgent(id) else { return }
        NSMenu.popUpContextMenu(menu, with: event, for: view)
    }

    // MARK: Camera

    private func fitScale() -> CGFloat {
        guard let plan, size.width > 0, size.height > 0 else { return 1 }
        return max(plan.size.width / size.width, plan.size.height / size.height)
    }

    /// Fit the floor to the view, then the user's zoom and pan.
    func placeCamera(eased: Bool = false) {
        cam.removeAction(forKey: "focusEase")
        guard let plan else { return }
        lens.fit = fitScale()
        lens.setZoom(lens.zoom)
        if !lens.isZoomed { panOffset = .zero }
        let s = lens.scale
        let visible = CGSize(width: size.width * s, height: size.height * s)
        // Keep the floor in view.
        let maxX = max(0, (plan.size.width - visible.width) / 2 + 40), maxY = max(0, (plan.size.height - visible.height) / 2 + 40)
        panOffset = CGPoint(x: min(maxX, max(-maxX, panOffset.x)), y: min(maxY, max(-maxY, panOffset.y)))
        let target = CGPoint(x: plan.size.width / 2 + panOffset.x, y: plan.size.height / 2 + panOffset.y)
        if eased && !reduceMotion {
            let ease = SKAction.group([.move(to: target, duration: 0.26), .scale(to: s, duration: 0.26)])
            ease.timingMode = .easeInEaseOut
            cam.run(ease, withKey: "focusEase")
        } else {
            cam.setScale(s)
            cam.position = target
        }
        showDetail(for: s)
    }

    /// What the floor shows at this distance: labels grow against the camera, and past the rooms'
    /// reach each room becomes its counts.
    private func showDetail(for s: CGFloat) {
        let d = OfficeDetail(cameraScale: s), k = OfficeDetail.labelScale(cameraScale: s)
        let changed = d != detail
        detail = d
        if k != labelScale {
            labelScale = k
            for dict in [tags, bubbles, reviewMarkers, alertMarkers] { for n in dict.values { n.setScale(k) } }
            for room in roomTiles {
                room.tile.setScale(k)
                room.tile.position = sp(tileCentre(room.unit, room.rect, height: 66 * k))
            }
            robot?.noteScale = k
        }
        if changed { refresh(force: true) }
    }

    /// A room's tile sits over the open floor above its desks when it fits there, so the people
    /// stay in sight; else in the middle of the room.
    private func tileCentre(_ unit: String, _ rect: CGRect, height: CGFloat) -> CGPoint {
        let desks = plan?.workstations.filter { ($0.office ?? "group") == unit && rect.contains($0.rect) } ?? []
        guard let deskTop = desks.map(\.rect.minY).min() else { return CGPoint(x: rect.midX, y: rect.midY) }
        let top = rect.minY + 48
        return deskTop - top >= height + 16 ? CGPoint(x: rect.midX, y: (top + deskTop) / 2) : CGPoint(x: rect.midX, y: rect.midY)
    }

    /// Whether there is floor outside the view to move to.
    var isZoomed: Bool { lens.isZoomed }

    private func interruptCameraEase() {
        guard cam.action(forKey: "focusEase") != nil, let plan else { return }
        cam.removeAction(forKey: "focusEase")
        lens.setZoom(lens.fitScale / cam.xScale)
        panOffset = CGPoint(x: cam.position.x - plan.size.width / 2, y: cam.position.y - plan.size.height / 2)
    }

    /// Zoom; with an anchor (a point in the scene), that point stays under the pointer.
    func zoom(by factor: CGFloat, at anchor: CGPoint? = nil) {
        interruptCameraEase()
        let before = cam.xScale
        lens.fit = fitScale()
        lens.setZoom(lens.zoom * factor)
        if !lens.isZoomed { panOffset = .zero }
        if let anchor, lens.isZoomed, let plan {
            let after = lens.scale
            let k = after / before
            let c = CGPoint(x: plan.size.width / 2 + panOffset.x, y: plan.size.height / 2 + panOffset.y)
            panOffset.x += (anchor.x - c.x) * (1 - k)
            panOffset.y += (anchor.y - c.y) * (1 - k)
        }
        placeCamera()
    }

    func pan(dx: CGFloat, dy: CGFloat) {
        interruptCameraEase()
        let s = cam.xScale
        panOffset.x -= dx * s
        panOffset.y += dy * s
        placeCamera()
    }

    func resetZoom() {
        lens.setZoom(1)
        panOffset = .zero
        placeCamera(eased: true)
    }

    /// Goes into a room (a floor rect): close enough to read it, centred on it.
    private func focus(on room: CGRect) {
        guard let plan else { return }
        lens.fit = fitScale()
        lens.setZoom(lens.fitScale / 1.0)
        let c = sp(CGPoint(x: room.midX, y: room.midY))
        panOffset = CGPoint(x: c.x - plan.size.width / 2, y: c.y - plan.size.height / 2)
        placeCamera(eased: true)
    }
}
