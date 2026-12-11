import AppKit
import Metal
import MetalKit
import QuartzCore
import RealityKit
import simd

/// The Office's own Metal renderer. RealityKit still builds the floor (its loaders, meshes and
/// materials are the scene description), but it never updates or draws: RealityKit spends ~3 ms of
/// CPU every frame however little changes (32% at 30 fps for the floor, 9.5% for two cubes).
/// Here the still building is merged into a few draws by texture, people and the robot are
/// skinned on the GPU from their sampled clips, and a frame costs a handful of encoder calls.
@MainActor final class Studio3DMetal {
    private let device: MTLDevice
    private lazy var uploads = device.makeCommandQueue()
    private var pipeline: MTLRenderPipelineState!
    private var blendPipeline: MTLRenderPipelineState!
    private var shadowPipeline: MTLRenderPipelineState!
    /// The greyed storeys: their depth first (colour off), then their nearest surface blended once.
    private var depthOnlyPipeline: MTLRenderPipelineState!
    /// A switch of storey: the frame as the old one was shown, laid over the new one and faded.
    private var fadePipeline: MTLRenderPipelineState!
    private var fadeFrom: MTLTexture?
    private var depthWrite: MTLDepthStencilState!
    private var depthRead: MTLDepthStencilState!
    private var ghostDepth: MTLDepthStencilState!
    private var ghostColor: MTLDepthStencilState!
    private var sampler: MTLSamplerState!
    private var white: MTLTexture!
    private var shadowMap: MTLTexture!
    private let shadowSize = 2048

    /// The still building: one vertex and index buffer, drawn in ranges that share a texture.
    private var staticVertices: MTLBuffer?
    private var staticIndices: MTLBuffer?
    private var staticRanges: [Range] = []
    /// Each storey's bounds (floor index → box), for the sun's shadow map.
    private var floorBounds: [Int: (min: SIMD3<Float>, max: SIMD3<Float>)] = [:]
    /// The storey in full (lit, shaded, its glass); the others are drawn greyed and see-through.
    /// nil: a building of one.
    var activeFloor: Int?
    /// Whether the storeys above the active one are drawn (greyed): not from straight above, where
    /// they would cover it.
    var ghostAbove = true
    /// How opaque a greyed storey is.
    private let ghostAlpha: Float = 0.28
    private func solid(_ floor: Int) -> Bool { activeFloor.map { $0 == floor } ?? true }
    private func ghost(_ floor: Int) -> Bool {
        guard let a = activeFloor, floor != a else { return false }
        return floor < a || ghostAbove
    }
    private func showsFloor(_ floor: Int) -> Bool { solid(floor) || ghost(floor) }

    /// What a monitor shows: its person's app while they work, dimmed on an alert, a screensaver
    /// while they are at the desk, dark when they are away.
    enum ScreenLook: Hashable { case off, idle, work, alert }
    /// Each monitor's pictures ("<agent>:<n>"), and how each person's monitors look now.
    private var screenFaces: [String: [ScreenLook: MTLTexture]] = [:]
    var screenLooks: [String: ScreenLook] = [:]

    /// A monitor's pictures, one per look.
    func setScreen(_ key: String, images: [ScreenLook: CGImage]) {
        let loader = MTKTextureLoader(device: device)
        screenFaces[key] = images.compactMapValues { try? loader.newTexture(cgImage: $0, options: [.SRGB: true, .generateMipmaps: true]) }
    }

    /// The texture a range is drawn with: a monitor's face shows its person's look.
    private func face(_ r: Range) -> MTLTexture {
        guard let key = r.screen, let faces = screenFaces[key], let agent = key.split(separator: ":").first else { return r.texture }
        return faces[screenLooks[String(agent)] ?? .off] ?? faces[.off] ?? r.texture
    }
    /// A storey switch under way: the storey that was active and how far the new one has faded in
    /// (0…1). Both are drawn from the same moving camera, so the dissolve never doubles the image.
    var switching: (from: Int?, progress: Float)?

    /// People and the robot: each drawn at its entity's place with its clip's pose.
    private var movers: [Mover] = []
    /// Clips by "model/clip": every frame's joint transforms.
    private var clips: [String: Clip] = [:]
    /// RealityKit hands out a new TextureResource wrapper on each read, so they are compared, not
    /// keyed by identity (a freed wrapper's address comes back for another texture).
    private var textures: [(resource: TextureResource, texture: MTLTexture)] = []
    private var lights: [Light] = []
    private var sun = (direction: SIMD3<Float>(0, -1, 0), color: SIMD3<Float>(repeating: 1))
    private var day = true

    /// What each mover looked like at the last frame drawn: where it stood, which clip and frame.
    private var drawnAs: [String: (place: float4x4, clip: String, frame: Int)] = [:]
    private var lastPoseFrame: TimeInterval = 0
    /// Poses that only breathe redraw this often; a mover that changes place redraws every beat.
    private let poseInterval: TimeInterval = 1.0 / 12
    private var colorMSAA: MTLTexture?
    private var depthMSAA: MTLTexture?
    private let samples = Int(ProcessInfo.processInfo.environment["STORMO_3D_MSAA"] ?? "") ?? 4
    private let shadows = ProcessInfo.processInfo.environment["STORMO_3D_NOSHADOW"] == nil

    struct Range { var texture: MTLTexture; var start: Int; var count: Int; var transparent: Bool; var shadows: Bool; var floor = 0; var screen: String? }
    struct Piece {
        var vertices: MTLBuffer
        var indices: MTLBuffer
        var ranges: [Range]
        /// The piece within its mover (its model entity and mesh instance).
        var local: float4x4
        var skeleton: Skeleton?
    }
    struct Skeleton {
        var names: [String]
        var parents: [Int?]
        var inverseBind: [float4x4]
        var rest: [float4x4]
    }
    final class Mover {
        let id: String
        let entity: Entity
        let model: String
        var floor = 0
        var pieces: [Piece] = []
        init(id: String, entity: Entity, model: String) { self.id = id; self.entity = entity; self.model = model }
    }
    struct Clip { var names: [String]; var frames: [[float4x4]]; var interval: Double }
    struct Light { var position: SIMD4<Float>; var color: SIMD4<Float> }

    /// A room's ceiling lights (night only): an office is lit while someone of its unit is in,
    /// the lobby and halls while anyone on the floor is, the server room always.
    struct Room {
        enum Kind: Equatable { case office(String), common, server }
        var min: SIMD3<Float>
        var max: SIMD3<Float>
        var kind: Kind
        var floor: Int
    }
    /// Matches the shader's RoomLight.
    struct RoomLight { var min: SIMD4<Float>; var max: SIMD4<Float>; var color: SIMD4<Float> }
    var rooms: [Room] = [] { didSet { levels = rooms.map { _ in 0 } } }
    private var levels: [Float] = []

    /// Sets each room's light from who is in (unit ids present per floor). True when it changed.
    func light(present: [Int: Set<String>]) -> Bool {
        guard !day else { return false }
        let next: [Float] = rooms.map { r in
            switch r.kind {
            case .office(let unit): present[r.floor]?.contains(unit) == true ? 1 : 0
            case .common: present[r.floor]?.isEmpty == false ? 0.85 : 0
            case .server: 0.6
            }
        }
        guard next != levels else { return false }
        levels = next
        return true
    }

    /// Matches the shader's Vertex (six float4).
    struct Vertex {
        var position: SIMD4<Float>   // w: 1 when unlit
        var normal: SIMD4<Float>
        var uv: SIMD4<Float>
        var color: SIMD4<Float>
        var joints: SIMD4<Float>
        var weights: SIMD4<Float>
    }
    struct Frame {
        var viewProj: float4x4
        var lightViewProj: float4x4
        var sunDirection: SIMD4<Float>
        var sunColor: SIMD4<Float>
        var skyTop: SIMD4<Float>
        var skyGround: SIMD4<Float>
        var counts: SIMD4<Int32>
    }
    struct Object {
        var model: float4x4
        var normal: float4x4
        var flags: SIMD4<Int32>
    }

    init?(device: MTLDevice) {
        self.device = device
        do {
            let lib = try device.makeLibrary(source: Studio3DMetalShaders.source, options: nil)
            let d = MTLRenderPipelineDescriptor()
            d.vertexFunction = lib.makeFunction(name: "vmain")
            d.fragmentFunction = lib.makeFunction(name: "fmain")
            d.colorAttachments[0].pixelFormat = .bgra8Unorm_srgb
            d.depthAttachmentPixelFormat = .depth32Float_stencil8
            d.stencilAttachmentPixelFormat = .depth32Float_stencil8
            d.rasterSampleCount = samples
            pipeline = try device.makeRenderPipelineState(descriptor: d)
            d.colorAttachments[0].isBlendingEnabled = true
            d.colorAttachments[0].sourceRGBBlendFactor = .sourceAlpha
            d.colorAttachments[0].destinationRGBBlendFactor = .oneMinusSourceAlpha
            d.colorAttachments[0].sourceAlphaBlendFactor = .one
            d.colorAttachments[0].destinationAlphaBlendFactor = .oneMinusSourceAlpha
            blendPipeline = try device.makeRenderPipelineState(descriptor: d)
            d.colorAttachments[0].isBlendingEnabled = false
            d.colorAttachments[0].writeMask = []
            depthOnlyPipeline = try device.makeRenderPipelineState(descriptor: d)
            let s = MTLRenderPipelineDescriptor()
            s.vertexFunction = lib.makeFunction(name: "vshadow")
            s.depthAttachmentPixelFormat = .depth32Float
            shadowPipeline = try device.makeRenderPipelineState(descriptor: s)
            let f = MTLRenderPipelineDescriptor()
            f.vertexFunction = lib.makeFunction(name: "vfull")
            f.fragmentFunction = lib.makeFunction(name: "ffade")
            f.colorAttachments[0].pixelFormat = .bgra8Unorm_srgb
            f.colorAttachments[0].isBlendingEnabled = true
            f.colorAttachments[0].sourceRGBBlendFactor = .sourceAlpha
            f.colorAttachments[0].destinationRGBBlendFactor = .oneMinusSourceAlpha
            f.colorAttachments[0].sourceAlphaBlendFactor = .one
            f.colorAttachments[0].destinationAlphaBlendFactor = .oneMinusSourceAlpha
            fadePipeline = try device.makeRenderPipelineState(descriptor: f)
        } catch {
            print("3d-metal: shaders failed: \(error)")
            return nil
        }
        // The active storey marks the stencil where it draws; the greyed ones draw only where it
        // did not, so they never cover it.
        let mark = MTLStencilDescriptor()
        mark.stencilCompareFunction = .always
        mark.depthStencilPassOperation = .replace
        let unmarked = MTLStencilDescriptor()
        unmarked.stencilCompareFunction = .equal
        unmarked.writeMask = 0
        let dw = MTLDepthStencilDescriptor()
        dw.depthCompareFunction = .less
        dw.isDepthWriteEnabled = true
        dw.frontFaceStencil = mark
        dw.backFaceStencil = mark
        depthWrite = device.makeDepthStencilState(descriptor: dw)
        dw.isDepthWriteEnabled = false
        depthRead = device.makeDepthStencilState(descriptor: dw)
        dw.frontFaceStencil = unmarked
        dw.backFaceStencil = unmarked
        dw.isDepthWriteEnabled = true
        ghostDepth = device.makeDepthStencilState(descriptor: dw)
        dw.isDepthWriteEnabled = false
        dw.depthCompareFunction = .lessEqual
        ghostColor = device.makeDepthStencilState(descriptor: dw)
        let sd = MTLSamplerDescriptor()
        sd.minFilter = .linear
        sd.magFilter = .linear
        sd.mipFilter = .linear
        sd.sAddressMode = .repeat
        sd.tAddressMode = .repeat
        sd.maxAnisotropy = 4
        sampler = device.makeSamplerState(descriptor: sd)
        let wd = MTLTextureDescriptor.texture2DDescriptor(pixelFormat: .rgba8Unorm_srgb, width: 1, height: 1, mipmapped: false)
        white = device.makeTexture(descriptor: wd)
        white.replace(region: MTLRegionMake2D(0, 0, 1, 1), mipmapLevel: 0, withBytes: [UInt8](repeating: 255, count: 4), bytesPerRow: 4)
        let sm = MTLTextureDescriptor.texture2DDescriptor(pixelFormat: .depth32Float, width: shadowSize, height: shadowSize, mipmapped: false)
        sm.usage = [.renderTarget, .shaderRead]
        sm.storageMode = .private
        shadowMap = device.makeTexture(descriptor: sm)
    }

    // MARK: Loading the scene RealityKit built

    /// Reads everything under `root`: the still building merged, the movers kept apart, the lights.
    func load(root: Entity, day: Bool, people: [String: (entity: Entity, model: String)], robot: Entity?, clips: [String: AnimationResource]) {
        self.day = day
        let started = CACurrentMediaTime()
        var moverRoots: [ObjectIdentifier: Mover] = [:]
        for (id, p) in people { moverRoots[ObjectIdentifier(p.entity)] = Mover(id: id, entity: p.entity, model: p.model) }
        if let robot { moverRoots[ObjectIdentifier(robot)] = Mover(id: "robot", entity: robot, model: "robot") }

        var groups: [GroupKey: (vertices: [Vertex], indices: [UInt32])] = [:]
        var groupTextures: [GroupKey: MTLTexture] = [:]
        lights = []

        func walk(_ e: Entity, shadows: Bool, floor: Int) {
            guard e.isEnabled else { return }
            let floor = e.name.hasPrefix("floor:") ? Int(e.name.dropFirst(6)) ?? floor : floor
            if let m = moverRoots[ObjectIdentifier(e)] {
                m.pieces = pieces(of: e)
                m.floor = floor
                return
            }
            if let l = e.components[DirectionalLightComponent.self] {
                let w = e.transformMatrix(relativeTo: nil)
                sun.direction = -simd_normalize(SIMD3(w.columns.2.x, w.columns.2.y, w.columns.2.z))
                sun.color = Self.linear(l.color) * l.intensity / 3600 * 2.0
            }
            if let l = e.components[PointLightComponent.self] {
                let p = e.position(relativeTo: nil)
                lights.append(Light(position: [p.x, p.y, p.z, l.attenuationRadius], color: SIMD4(Self.linear(l.color) * l.intensity / 7000 * 1.6, 0)))
            }
            let casts = shadows && (e.components[DynamicLightShadowComponent.self]?.castsShadow ?? true)
            if let model = e.components[ModelComponent.self] {
                let world = e.transformMatrix(relativeTo: nil)
                let contents = model.mesh.contents
                let byID = Dictionary(contents.models.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
                for inst in contents.instances {
                    guard let mm = byID[inst.model] else { continue }
                    let t = world * inst.transform
                    let nm = Self.normalMatrix(t)
                    for part in mm.parts {
                        let mat = Self.read(model.materials[safe: part.materialIndex])
                        let tex = texture(mat.texture)
                        // A monitor's face ("screen:<agent>:<n>") is drawn on its own: its picture follows its person.
                        let screen = e.name.hasPrefix("screen:") ? String(e.name.dropFirst(7)) : nil
                        let key = GroupKey(texture: ObjectIdentifier(tex), transparent: mat.transparent, shadows: casts, floor: floor, screen: screen)
                        groupTextures[key] = tex
                        var g = groups[key] ?? ([], [])
                        let base = UInt32(g.vertices.count)
                        append(part, mat, transform: t, normalMatrix: nm, to: &g.vertices, joints: nil)
                        for i in part.triangleIndices?.elements ?? Array(0..<UInt32(part.positions.count)) { g.indices.append(base + i) }
                        groups[key] = g
                        var b = floorBounds[floor] ?? (SIMD3(repeating: .infinity), SIMD3(repeating: -.infinity))
                        for v in g.vertices[Int(base)...] {
                            b.min = simd_min(b.min, SIMD3(v.position.x, v.position.y, v.position.z))
                            b.max = simd_max(b.max, SIMD3(v.position.x, v.position.y, v.position.z))
                        }
                        floorBounds[floor] = b
                    }
                }
            }
            for c in e.children { walk(c, shadows: casts, floor: floor) }
        }
        walk(root, shadows: true, floor: 0)

        var vertices: [Vertex] = [], indices: [UInt32] = []
        staticRanges = []
        for (key, g) in groups.sorted(by: { !$0.key.transparent && $1.key.transparent }) {
            let base = UInt32(vertices.count)
            staticRanges.append(Range(texture: groupTextures[key]!, start: indices.count, count: g.indices.count, transparent: key.transparent, shadows: key.shadows, floor: key.floor, screen: key.screen))
            vertices.append(contentsOf: g.vertices)
            indices.append(contentsOf: g.indices.map { $0 + base })
        }
        staticVertices = vertices.isEmpty ? nil : device.makeBuffer(bytes: vertices, length: vertices.count * MemoryLayout<Vertex>.stride)
        staticIndices = indices.isEmpty ? nil : device.makeBuffer(bytes: indices, length: indices.count * 4)
        movers = Array(moverRoots.values)
        for (key, a) in clips { if let c = Self.sampled(a.definition) { self.clips[key] = c } }
        print("3d-metal: \(vertices.count) vertices, \(indices.count / 3) triangles in \(staticRanges.count) draws; \(movers.count) movers, \(self.clips.count) clips, \(lights.count) lamps, \(textures.count) textures, loaded in \(String(format: "%.2f", CACurrentMediaTime() - started)) s")
    }

    private struct GroupKey: Hashable { var texture: ObjectIdentifier; var transparent: Bool; var shadows: Bool; var floor: Int; var screen: String? }

    private func pieces(of root: Entity) -> [Piece] {
        var out: [Piece] = []
        func walk(_ e: Entity) {
            if let model = e.components[ModelComponent.self] {
                let rel = e.transformMatrix(relativeTo: root)
                let contents = model.mesh.contents
                let skeletons = Dictionary(contents.skeletons.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
                let byID = Dictionary(contents.models.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
                for inst in contents.instances {
                    guard let mm = byID[inst.model] else { continue }
                    var vertices: [Vertex] = [], indices: [UInt32] = [], ranges: [Range] = []
                    var skeleton: Skeleton?
                    for part in mm.parts {
                        let mat = Self.read(model.materials[safe: part.materialIndex])
                        let base = UInt32(vertices.count)
                        if skeleton == nil, let sid = part.skeletonID, let s = skeletons[sid] {
                            skeleton = Skeleton(names: s.joints.map(\.name), parents: s.joints.map(\.parentIndex),
                                                inverseBind: s.joints.map(\.inverseBindPoseMatrix), rest: s.joints.map { $0.restPoseTransform.matrix })
                        }
                        append(part, mat, transform: matrix_identity_float4x4, normalMatrix: matrix_identity_float3x3, to: &vertices,
                               joints: part.jointInfluences.map { Array($0.influences.elements) })
                        let tri = part.triangleIndices?.elements ?? Array(0..<UInt32(part.positions.count))
                        ranges.append(Range(texture: texture(mat.texture), start: indices.count, count: tri.count, transparent: mat.transparent, shadows: true, screen: nil))
                        indices.append(contentsOf: tri.map { $0 + base })
                    }
                    guard !vertices.isEmpty,
                          let vb = device.makeBuffer(bytes: vertices, length: vertices.count * MemoryLayout<Vertex>.stride),
                          let ib = device.makeBuffer(bytes: indices, length: indices.count * 4) else { continue }
                    out.append(Piece(vertices: vb, indices: ib, ranges: ranges, local: rel * inst.transform, skeleton: skeleton))
                }
            }
            for c in e.children { walk(c) }
        }
        walk(root)
        return out
    }

    private func append(_ part: MeshResource.Part, _ mat: Mat, transform: float4x4, normalMatrix: float3x3, to out: inout [Vertex], joints: [MeshJointInfluence]?) {
        let positions = part.positions.elements
        let normals = part.normals?.elements
        let uvs = part.textureCoordinates?.elements
        let per = joints.map { positions.isEmpty ? 0 : $0.count / positions.count } ?? 0
        out.reserveCapacity(out.count + positions.count)
        for i in positions.indices {
            let p = transform * SIMD4(positions[i], 1)
            let n = normals.map { simd_normalize(normalMatrix * $0[i]) } ?? [0, 1, 0]
            var uv = uvs?[i] ?? .zero
            uv = uv * mat.uvScale + mat.uvOffset
            var j = SIMD4<Float>(repeating: 0), w = SIMD4<Float>(repeating: 0)
            if let joints, per > 0 {
                for k in 0..<min(per, 4) {
                    let inf = joints[i * per + k]
                    j[k] = Float(inf.jointIndex)
                    w[k] = inf.weight
                }
                let sum = w.x + w.y + w.z + w.w
                if sum > 0 { w /= sum }
            }
            out.append(Vertex(position: SIMD4(p.x, p.y, p.z, mat.unlit ? 1 : 0), normal: SIMD4(n, 0),
                              uv: SIMD4(uv.x, 1 - uv.y, 0, 0), color: mat.color, joints: j, weights: w))
        }
    }

    // MARK: Materials and textures

    struct Mat {
        var color = SIMD4<Float>(1, 1, 1, 1)
        var texture: TextureResource?
        var unlit = false
        var transparent = false
        var uvScale = SIMD2<Float>(1, 1)
        var uvOffset = SIMD2<Float>(0, 0)
    }

    static func read(_ m: (any RealityKit.Material)?) -> Mat {
        var out = Mat()
        if let p = m as? PhysicallyBasedMaterial {
            out.color = SIMD4(linear(p.baseColor.tint), Float(p.baseColor.tint.alphaComponent))
            out.texture = p.baseColor.texture?.resource
            if case .transparent(let o) = p.blending { out.transparent = true; out.color.w *= o.scale }
            out.uvScale = p.textureCoordinateTransform.scale
            out.uvOffset = p.textureCoordinateTransform.offset
        } else if let u = m as? UnlitMaterial {
            out.color = SIMD4(linear(u.color.tint), Float(u.color.tint.alphaComponent))
            out.texture = u.color.texture?.resource
            out.unlit = true
            if case .transparent(let o) = u.blending { out.transparent = true; out.color.w *= o.scale }
        } else if let s = m as? SimpleMaterial {
            out.color = SIMD4(linear(s.color.tint), Float(s.color.tint.alphaComponent))
            out.texture = s.color.texture?.resource
            out.transparent = out.color.w < 0.99
        }
        return out
    }

    /// The Metal copy of a RealityKit texture (an sRGB view when it was stored plain).
    private func texture(_ r: TextureResource?) -> MTLTexture {
        guard let r else { return white }
        if let t = textures.first(where: { $0.resource == r })?.texture { return t }
        let d = MTLTextureDescriptor.texture2DDescriptor(pixelFormat: r.pixelFormat, width: r.width, height: r.height, mipmapped: true)
        d.usage = [.shaderRead, .shaderWrite, .pixelFormatView]
        d.storageMode = .private
        guard let t = device.makeTexture(descriptor: d), (try? r.copy(to: t)) != nil else {
            print("3d-metal: texture copy failed (\(r.width)×\(r.height) \(r.pixelFormat.rawValue))")
            textures.append((r, white))
            return white
        }
        if t.mipmapLevelCount > 1, let cb = uploads?.makeCommandBuffer(), let blit = cb.makeBlitCommandEncoder() {
            blit.generateMipmaps(for: t)
            blit.endEncoding()
            cb.commit()
        }
        var out: MTLTexture = t
        switch r.pixelFormat {
        case .rgba8Unorm: out = t.makeTextureView(pixelFormat: .rgba8Unorm_srgb) ?? t
        case .bgra8Unorm: out = t.makeTextureView(pixelFormat: .bgra8Unorm_srgb) ?? t
        default: break
        }
        textures.append((r, out))
        return out
    }

    static func linear(_ c: NSColor) -> SIMD3<Float> {
        let s = c.usingColorSpace(.sRGB) ?? c
        func f(_ v: CGFloat) -> Float {
            let x = Float(v)
            return x <= 0.04045 ? x / 12.92 : powf((x + 0.055) / 1.055, 2.4)
        }
        return [f(s.redComponent), f(s.greenComponent), f(s.blueComponent)]
    }

    static func normalMatrix(_ m: float4x4) -> float3x3 {
        float3x3(SIMD3(m.columns.0.x, m.columns.0.y, m.columns.0.z),
                 SIMD3(m.columns.1.x, m.columns.1.y, m.columns.1.z),
                 SIMD3(m.columns.2.x, m.columns.2.y, m.columns.2.z)).inverse.transpose
    }

    /// The joint frames inside a loaded clip (USD clips arrive wrapped in groups and views).
    static func sampled(_ d: any AnimationDefinition) -> Clip? {
        if let s = d as? SampledAnimation<JointTransforms> {
            return Clip(names: s.jointNames, frames: s.frames.map { $0.map(\.matrix) }, interval: s.frameInterval > 0 ? Double(s.frameInterval) : 1.0 / 24)
        }
        if let g = d as? AnimationGroup { for c in g.group { if let s = sampled(c) { return s } } }
        if let v = d as? AnimationView, let src = v.source { return sampled(src) }
        return nil
    }

    // MARK: Frames

    /// Whether the floor looks different from the last frame drawn (and if so, that frame is
    /// now the reference). Clips of a handful of frames (sit, holding) count as still.
    func changed(clipState: [String: (clip: String, start: TimeInterval)], now: TimeInterval) -> Bool {
        var moved = false, posed = false
        var next: [String: (place: float4x4, clip: String, frame: Int)] = [:]
        for m in movers where showsFloor(m.floor) {
            let place = m.entity.isEnabled ? m.entity.transformMatrix(relativeTo: nil) : float4x4()
            let state = clipState[m.id]
            var frame = 0
            if let state, let c = clips["\(m.model)/\(state.clip)"], c.frames.count > 5 {
                frame = Int(max(0, now - state.start) / c.interval) % c.frames.count
            }
            let clip = state?.clip ?? ""
            next[m.id] = (place, clip, frame)
            guard let was = drawnAs[m.id] else { moved = true; continue }
            if was.place != place || was.clip != clip { moved = true } else if was.frame != frame { posed = true }
        }
        let draw = moved || (posed && now - lastPoseFrame >= poseInterval)
        if draw {
            drawnAs = next
            lastPoseFrame = now
        }
        return draw
    }

    /// Draws one frame into `target` (resolved from 4× MSAA), on `cb`. While the storey switches,
    /// the old storey's frame is drawn too and laid over the new one, fading out.
    func encode(into target: MTLTexture, cb: MTLCommandBuffer, camera: Entity, fovDegrees: Float, clipState: [String: (clip: String, start: TimeInterval)], now: TimeInterval) {
        guard let switching, switching.from != activeFloor, switching.progress < 1 else {
            fadeFrom = nil
            encodeScene(into: target, cb: cb, camera: camera, fovDegrees: fovDegrees, clipState: clipState, now: now)
            return
        }
        if fadeFrom == nil || fadeFrom!.width != target.width || fadeFrom!.height != target.height {
            let d = MTLTextureDescriptor.texture2DDescriptor(pixelFormat: target.pixelFormat, width: target.width, height: target.height, mipmapped: false)
            d.usage = [.renderTarget, .shaderRead]
            d.storageMode = .private
            fadeFrom = device.makeTexture(descriptor: d)
        }
        guard let fadeFrom else {
            encodeScene(into: target, cb: cb, camera: camera, fovDegrees: fovDegrees, clipState: clipState, now: now)
            return
        }
        let active = activeFloor
        activeFloor = switching.from
        encodeScene(into: fadeFrom, cb: cb, camera: camera, fovDegrees: fovDegrees, clipState: clipState, now: now)
        activeFloor = active
        encodeScene(into: target, cb: cb, camera: camera, fovDegrees: fovDegrees, clipState: clipState, now: now)
        let rp = MTLRenderPassDescriptor()
        rp.colorAttachments[0].texture = target
        rp.colorAttachments[0].loadAction = .load
        rp.colorAttachments[0].storeAction = .store
        guard let enc = cb.makeRenderCommandEncoder(descriptor: rp) else { return }
        var alpha = 1 - switching.progress
        enc.setRenderPipelineState(fadePipeline)
        enc.setFragmentTexture(fadeFrom, index: 0)
        enc.setFragmentBytes(&alpha, length: MemoryLayout<Float>.stride, index: 0)
        enc.drawPrimitives(type: .triangle, vertexStart: 0, vertexCount: 3)
        enc.endEncoding()
    }

    private func encodeScene(into target: MTLTexture, cb: MTLCommandBuffer, camera: Entity, fovDegrees: Float, clipState: [String: (clip: String, start: TimeInterval)], now: TimeInterval) {
        if colorMSAA == nil || colorMSAA!.width != target.width || colorMSAA!.height != target.height {
            let c = MTLTextureDescriptor.texture2DDescriptor(pixelFormat: .bgra8Unorm_srgb, width: target.width, height: target.height, mipmapped: false)
            c.textureType = samples > 1 ? .type2DMultisample : .type2D
            c.sampleCount = samples
            c.usage = .renderTarget
            c.storageMode = .memoryless
            colorMSAA = device.makeTexture(descriptor: c)
            c.pixelFormat = .depth32Float_stencil8
            depthMSAA = device.makeTexture(descriptor: c)
        }
        let aspect = Float(target.width) / Float(max(1, target.height))
        let view = camera.transformMatrix(relativeTo: nil).inverse
        let proj = Self.perspective(fovY: fovDegrees * .pi / 180, aspect: aspect, near: 5, far: 300)
        let lightViewProj = shadowMatrix()
        let skyTop: SIMD3<Float> = day ? [1.0, 0.94, 0.80] : [0.075, 0.09, 0.22]
        let skyGround: SIMD3<Float> = day ? [0.30, 0.20, 0.12] : [0.02, 0.015, 0.015]
        let ambient: Float = day ? 0.55 : 0.55
        var frame = Frame(viewProj: proj * view, lightViewProj: lightViewProj,
                          sunDirection: SIMD4(sun.direction, 0), sunColor: SIMD4(sun.color, 0),
                          skyTop: SIMD4(skyTop * ambient, 0), skyGround: SIMD4(skyGround * ambient, 0),
                          counts: [Int32(min(lights.count, 32)), Int32(min(rooms.count, 64)), Int32(ghostAlpha * 1000), 0])
        var roomData: [RoomLight] = rooms.indices.prefix(64).map { i in
            let r = rooms[i], level = levels.indices.contains(i) ? levels[i] : 0
            let color: SIMD3<Float> = r.kind == .server ? [0.55, 0.7, 0.9] : [1.0, 0.93, 0.82]
            return RoomLight(min: SIMD4(r.min, level), max: SIMD4(r.max, 0), color: SIMD4(color * level, 0))
        }
        if roomData.isEmpty { roomData = [RoomLight(min: .zero, max: .zero, color: .zero)] }
        var lightData = lights.prefix(32).map { $0 }
        if lightData.isEmpty { lightData = [Light(position: .zero, color: .zero)] }

        // Who is where, in which pose.
        var drawn: [(piece: Piece, object: Object, palette: [float4x4], ghost: Bool)] = []
        for m in movers where m.entity.isEnabled && showsFloor(m.floor) {
            let world = m.entity.transformMatrix(relativeTo: nil)
            let state = clipState[m.id]
            let clip = state.flatMap { clips["\(m.model)/\($0.clip)"] }
            for p in m.pieces {
                let model = world * p.local
                var palette: [float4x4] = []
                if let s = p.skeleton { palette = Self.palette(s, clip: clip, time: now - (state?.start ?? now)) }
                let nm = Self.normalMatrix(model)
                let n4 = float4x4(SIMD4(nm.columns.0, 0), SIMD4(nm.columns.1, 0), SIMD4(nm.columns.2, 0), SIMD4(0, 0, 0, 1))
                let g = ghost(m.floor)
                drawn.append((p, Object(model: model, normal: n4, flags: [palette.isEmpty ? 0 : 1, g ? 1 : 0, 0, 0]),
                              palette.isEmpty ? [matrix_identity_float4x4] : palette, g))
            }
        }
        var still = Object(model: matrix_identity_float4x4, normal: matrix_identity_float4x4, flags: .zero)
        let identityPalette = [matrix_identity_float4x4]

        // The sun's shadow map.
        let sp = MTLRenderPassDescriptor()
        sp.depthAttachment.texture = shadowMap
        sp.depthAttachment.loadAction = .clear
        sp.depthAttachment.storeAction = .store
        sp.depthAttachment.clearDepth = 1
        if let enc = cb.makeRenderCommandEncoder(descriptor: sp) {
            enc.setRenderPipelineState(shadowPipeline)
            enc.setDepthStencilState(depthWrite)
            enc.setDepthBias(0.002, slopeScale: 2, clamp: 0.01)
            enc.setVertexBytes(&frame, length: MemoryLayout<Frame>.stride, index: 1)
            if shadows, let vb = staticVertices, let ib = staticIndices {
                enc.setVertexBuffer(vb, offset: 0, index: 0)
                enc.setVertexBytes(&still, length: MemoryLayout<Object>.stride, index: 2)
                enc.setVertexBytes(identityPalette, length: 64, index: 3)
                for r in staticRanges where r.shadows && !r.transparent && solid(r.floor) {
                    enc.drawIndexedPrimitives(type: .triangle, indexCount: r.count, indexType: .uint32, indexBuffer: ib, indexBufferOffset: r.start * 4)
                }
            }
            for d in drawn where shadows && !d.ghost {
                var o = d.object
                enc.setVertexBuffer(d.piece.vertices, offset: 0, index: 0)
                enc.setVertexBytes(&o, length: MemoryLayout<Object>.stride, index: 2)
                enc.setVertexBytes(d.palette, length: d.palette.count * 64, index: 3)
                for r in d.piece.ranges {
                    enc.drawIndexedPrimitives(type: .triangle, indexCount: r.count, indexType: .uint32, indexBuffer: d.piece.indices, indexBufferOffset: r.start * 4)
                }
            }
            enc.endEncoding()
        }

        // The view.
        let rp = MTLRenderPassDescriptor()
        if samples > 1 {
            rp.colorAttachments[0].texture = colorMSAA
            rp.colorAttachments[0].resolveTexture = target
            rp.colorAttachments[0].storeAction = .multisampleResolve
        } else {
            rp.colorAttachments[0].texture = target
            rp.colorAttachments[0].storeAction = .store
        }
        rp.colorAttachments[0].loadAction = .clear
        rp.colorAttachments[0].clearColor = MTLClearColor(red: 0.024, green: 0.017, blue: 0.013, alpha: 1)
        rp.depthAttachment.texture = depthMSAA
        rp.depthAttachment.loadAction = .clear
        rp.depthAttachment.storeAction = .dontCare
        rp.depthAttachment.clearDepth = 1
        rp.stencilAttachment.texture = depthMSAA
        rp.stencilAttachment.loadAction = .clear
        rp.stencilAttachment.storeAction = .dontCare
        rp.stencilAttachment.clearStencil = 0
        guard let enc = cb.makeRenderCommandEncoder(descriptor: rp) else { return }
        enc.setStencilReferenceValue(1)
        enc.setVertexBytes(&frame, length: MemoryLayout<Frame>.stride, index: 1)
        enc.setFragmentBytes(&frame, length: MemoryLayout<Frame>.stride, index: 1)
        enc.setFragmentBytes(lightData, length: lightData.count * MemoryLayout<Light>.stride, index: 4)
        enc.setFragmentBytes(roomData, length: roomData.count * MemoryLayout<RoomLight>.stride, index: 5)
        enc.setFragmentTexture(shadowMap, index: 1)
        enc.setFragmentSamplerState(sampler, index: 0)
        for transparent in [false, true] {
            enc.setRenderPipelineState(transparent ? blendPipeline : pipeline)
            enc.setDepthStencilState(transparent ? depthRead : depthWrite)
            if let vb = staticVertices, let ib = staticIndices {
                enc.setVertexBuffer(vb, offset: 0, index: 0)
                enc.setVertexBytes(&still, length: MemoryLayout<Object>.stride, index: 2)
                enc.setVertexBytes(identityPalette, length: 64, index: 3)
                for r in staticRanges where r.transparent == transparent && solid(r.floor) {
                    enc.setFragmentTexture(face(r), index: 0)
                    enc.drawIndexedPrimitives(type: .triangle, indexCount: r.count, indexType: .uint32, indexBuffer: ib, indexBufferOffset: r.start * 4)
                }
            }
            for d in drawn where !d.ghost {
                var o = d.object
                enc.setVertexBuffer(d.piece.vertices, offset: 0, index: 0)
                enc.setVertexBytes(&o, length: MemoryLayout<Object>.stride, index: 2)
                enc.setVertexBytes(d.palette, length: d.palette.count * 64, index: 3)
                for r in d.piece.ranges where r.transparent == transparent {
                    enc.setFragmentTexture(r.texture, index: 0)
                    enc.drawIndexedPrimitives(type: .triangle, indexCount: r.count, indexType: .uint32, indexBuffer: d.piece.indices, indexBufferOffset: r.start * 4)
                }
            }
        }

        // The other storeys, greyed, round the active one (never over it): their depth, then only
        // their nearest surface blended (alpha over unsorted merged geometry shows walls through walls).
        if activeFloor != nil {
            enc.setStencilReferenceValue(0)
            var ghostStill = Object(model: matrix_identity_float4x4, normal: matrix_identity_float4x4, flags: [0, 1, 0, 0])
            for pass in 0..<2 {
                enc.setRenderPipelineState(pass == 0 ? depthOnlyPipeline : blendPipeline)
                enc.setDepthStencilState(pass == 0 ? ghostDepth : ghostColor)
                if let vb = staticVertices, let ib = staticIndices {
                    enc.setVertexBuffer(vb, offset: 0, index: 0)
                    enc.setVertexBytes(&ghostStill, length: MemoryLayout<Object>.stride, index: 2)
                    enc.setVertexBytes(identityPalette, length: 64, index: 3)
                    for r in staticRanges where !r.transparent && ghost(r.floor) {
                        enc.setFragmentTexture(face(r), index: 0)
                        enc.drawIndexedPrimitives(type: .triangle, indexCount: r.count, indexType: .uint32, indexBuffer: ib, indexBufferOffset: r.start * 4)
                    }
                }
                for d in drawn where d.ghost {
                    var o = d.object
                    enc.setVertexBuffer(d.piece.vertices, offset: 0, index: 0)
                    enc.setVertexBytes(&o, length: MemoryLayout<Object>.stride, index: 2)
                    enc.setVertexBytes(d.palette, length: d.palette.count * 64, index: 3)
                    for r in d.piece.ranges where !r.transparent {
                        enc.setFragmentTexture(r.texture, index: 0)
                        enc.drawIndexedPrimitives(type: .triangle, indexCount: r.count, indexType: .uint32, indexBuffer: d.piece.indices, indexBufferOffset: r.start * 4)
                    }
                }
            }
        }
        enc.endEncoding()
    }

    /// Skinning matrices for a skeleton at `time` into its clip (the rest pose without one).
    static func palette(_ s: Skeleton, clip: Clip?, time: TimeInterval) -> [float4x4] {
        var local = s.rest
        if let clip, !clip.frames.isEmpty {
            let i = Int(max(0, time) / clip.interval) % clip.frames.count
            let f = clip.frames[i]
            for (j, name) in s.names.enumerated() {
                if let k = clip.names.firstIndex(of: name), k < f.count { local[j] = f[k] }
            }
        }
        var model = [float4x4](repeating: matrix_identity_float4x4, count: local.count)
        for j in local.indices {
            model[j] = (s.parents[j].map { $0 < j ? model[$0] : matrix_identity_float4x4 } ?? matrix_identity_float4x4) * local[j]
        }
        return model.indices.map { model[$0] * s.inverseBind[$0] }
    }

    /// The sun's view of the floor: an orthographic box around everything still.
    private func shadowMatrix() -> float4x4 {
        let shown = floorBounds.filter { solid($0.key) }.values
        let bounds = (min: shown.map(\.min).reduce(SIMD3<Float>(repeating: .infinity)) { simd_min($0, $1) },
                      max: shown.map(\.max).reduce(SIMD3<Float>(repeating: -.infinity)) { simd_max($0, $1) })
        guard bounds.min.x.isFinite else { return matrix_identity_float4x4 }
        let center = (bounds.min + bounds.max) / 2
        let radius = simd_length(bounds.max - bounds.min) / 2
        let eye = center - sun.direction * radius * 2
        let up: SIMD3<Float> = abs(sun.direction.y) > 0.99 ? [0, 0, 1] : [0, 1, 0]
        let view = Self.lookAt(eye: eye, center: center, up: up)
        var lo = SIMD3<Float>(repeating: .infinity), hi = SIMD3<Float>(repeating: -.infinity)
        for x in [bounds.min.x, bounds.max.x] { for y in [bounds.min.y, bounds.max.y] { for z in [bounds.min.z, bounds.max.z] {
            let p = view * SIMD4(x, y, z, 1)
            lo = simd_min(lo, SIMD3(p.x, p.y, p.z))
            hi = simd_max(hi, SIMD3(p.x, p.y, p.z))
        } } }
        let near = -hi.z - 1, far = -lo.z + 1
        return Self.ortho(left: lo.x, right: hi.x, bottom: lo.y, top: hi.y, near: near, far: far) * view
    }

    static func perspective(fovY: Float, aspect: Float, near: Float, far: Float) -> float4x4 {
        let y = 1 / tan(fovY / 2), x = y / aspect, z = far / (near - far)
        return float4x4(SIMD4(x, 0, 0, 0), SIMD4(0, y, 0, 0), SIMD4(0, 0, z, -1), SIMD4(0, 0, z * near, 0))
    }

    static func ortho(left l: Float, right r: Float, bottom b: Float, top t: Float, near n: Float, far f: Float) -> float4x4 {
        float4x4(SIMD4(2 / (r - l), 0, 0, 0), SIMD4(0, 2 / (t - b), 0, 0), SIMD4(0, 0, 1 / (n - f), 0),
                 SIMD4((l + r) / (l - r), (t + b) / (b - t), n / (n - f), 1))
    }

    static func lookAt(eye: SIMD3<Float>, center: SIMD3<Float>, up: SIMD3<Float>) -> float4x4 {
        let z = simd_normalize(eye - center), x = simd_normalize(simd_cross(up, z)), y = simd_cross(z, x)
        return float4x4(SIMD4(x.x, y.x, z.x, 0), SIMD4(x.y, y.y, z.y, 0), SIMD4(x.z, y.z, z.z, 0),
                        SIMD4(-simd_dot(x, eye), -simd_dot(y, eye), -simd_dot(z, eye), 1))
    }
}

private extension Array {
    subscript(safe i: Int) -> Element? { indices.contains(i) ? self[i] : nil }
}
