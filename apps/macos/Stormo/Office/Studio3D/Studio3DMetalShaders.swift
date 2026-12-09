/// The Office renderer's shaders, compiled at run time (a .metal file would build into Release too).
enum Studio3DMetalShaders {
    static let source = """
    #include <metal_stdlib>
    using namespace metal;

    struct Vertex { float4 position; float4 normal; float4 uv; float4 color; float4 joints; float4 weights; };
    struct Frame {
        float4x4 viewProj; float4x4 lightViewProj;
        float4 sunDirection; float4 sunColor; float4 skyTop; float4 skyGround;
        int4 counts;
    };
    struct Object { float4x4 model; float4x4 normal; int4 flags; };
    struct Light { float4 position; float4 color; };
    struct RoomLight { float4 lo; float4 hi; float4 color; };

    struct Out {
        float4 position [[position]];
        float3 world;
        float3 normal;
        float2 uv;
        float4 color;
        float unlit;
        float ghost;
        float4 light;
    };

    static float4x4 skin(constant float4x4* palette, Vertex v) {
        return palette[int(v.joints.x)] * v.weights.x + palette[int(v.joints.y)] * v.weights.y
             + palette[int(v.joints.z)] * v.weights.z + palette[int(v.joints.w)] * v.weights.w;
    }

    vertex Out vmain(uint vid [[vertex_id]],
                     const device Vertex* vertices [[buffer(0)]],
                     constant Frame& f [[buffer(1)]],
                     constant Object& o [[buffer(2)]],
                     constant float4x4* palette [[buffer(3)]]) {
        Vertex v = vertices[vid];
        float4 p = float4(v.position.xyz, 1);
        float4 n = float4(v.normal.xyz, 0);
        if (o.flags.x != 0) {
            float4x4 m = skin(palette, v);
            p = m * p;
            n = m * n;
        }
        float4 w = o.model * p;
        Out out;
        out.position = f.viewProj * w;
        out.world = w.xyz;
        out.normal = normalize((o.normal * n).xyz);
        out.uv = v.uv.xy;
        out.color = v.color;
        out.unlit = v.position.w;
        out.ghost = float(o.flags.y);
        out.light = f.lightViewProj * w;
        return out;
    }

    vertex float4 vshadow(uint vid [[vertex_id]],
                          const device Vertex* vertices [[buffer(0)]],
                          constant Frame& f [[buffer(1)]],
                          constant Object& o [[buffer(2)]],
                          constant float4x4* palette [[buffer(3)]]) {
        Vertex v = vertices[vid];
        float4 p = float4(v.position.xyz, 1);
        if (o.flags.x != 0) { p = skin(palette, v) * p; }
        return f.lightViewProj * (o.model * p);
    }

    fragment float4 fmain(Out in [[stage_in]],
                          constant Frame& f [[buffer(1)]],
                          constant Light* lights [[buffer(4)]],
                          constant RoomLight* rooms [[buffer(5)]],
                          texture2d<float> tex [[texture(0)]],
                          depth2d<float> shadow [[texture(1)]],
                          sampler s [[sampler(0)]]) {
        float4 base = in.color * tex.sample(s, in.uv);
        float3 n = normalize(in.normal);
        float3 ambient = mix(f.skyGround.rgb, f.skyTop.rgb, n.y * 0.5 + 0.5);
        // Another storey: greyed, lit only by the sky and the sun, see-through.
        if (in.ghost > 0.5) {
            float grey = dot(base.rgb, float3(0.299, 0.587, 0.114));
            float3 g = float3(grey) * (in.unlit > 0.5 ? float3(0.7) : ambient * 1.4 + f.sunColor.rgb * 0.35 * max(dot(n, -f.sunDirection.xyz), 0.0));
            return float4(mix(g, float3(0.5, 0.52, 0.56) * (ambient.g * 2.0 + 0.1), 0.35), float(f.counts.z) / 1000.0);
        }
        if (in.unlit > 0.5) { return base; }

        float3 lp = in.light.xyz / in.light.w;
        float2 suv = float2(lp.x * 0.5 + 0.5, -lp.y * 0.5 + 0.5);
        constexpr sampler cmp(coord::normalized, filter::linear, address::clamp_to_edge, compare_func::less_equal);
        float lit = 0;
        float texel = 1.0 / 2048.0;
        for (int y = -1; y <= 1; y++) {
            for (int x = -1; x <= 1; x++) {
                lit += shadow.sample_compare(cmp, suv + float2(x, y) * texel, lp.z - 0.0015);
            }
        }
        lit /= 9.0;
        if (any(suv < 0.0) || any(suv > 1.0)) { lit = 1; }

        float ndl = max(dot(n, -f.sunDirection.xyz), 0.0);
        float3 c = base.rgb * (ambient + f.sunColor.rgb * ndl * lit);
        for (int i = 0; i < f.counts.x; i++) {
            float3 d = lights[i].position.xyz - in.world;
            float dist = length(d);
            float a = saturate(1.0 - dist / max(lights[i].position.w, 0.01));
            c += base.rgb * lights[i].color.rgb * a * a * max(dot(n, d / max(dist, 1e-4)), 0.0);
        }
        // Ceiling lights: an even, warm wash over a lit room, softer at its walls; floors and desk
        // tops (facing up) get the most, walls a little less.
        for (int i = 0; i < f.counts.y; i++) {
            float3 lo = rooms[i].lo.xyz, hi = rooms[i].hi.xyz;
            if (rooms[i].lo.w <= 0.0) { continue; }
            float3 p = in.world;
            if (p.y < lo.y || p.y > hi.y) { continue; }
            float2 d2 = min(p.xz - lo.xz, hi.xz - p.xz) + 0.12;
            float d = min(d2.x, d2.y);
            if (d < 0.0) { continue; }
            float edge = 0.75 + 0.25 * smoothstep(0.0, 0.8, d);
            c += base.rgb * rooms[i].color.rgb * edge * (0.55 + 0.45 * max(n.y, 0.0));
        }
        return float4(c, base.a);
    }

    // A storey switch: the old storey's frame over the new one, fading out.
    struct Full { float4 position [[position]]; float2 uv; };
    vertex Full vfull(uint vid [[vertex_id]]) {
        float2 p = float2((vid << 1) & 2, vid & 2);
        Full out;
        out.position = float4(p * 2.0 - 1.0, 0, 1);
        out.uv = float2(p.x, 1.0 - p.y);
        return out;
    }
    fragment float4 ffade(Full in [[stage_in]], texture2d<float> tex [[texture(0)]], constant float& alpha [[buffer(0)]]) {
        constexpr sampler s(filter::nearest);
        return float4(tex.sample(s, in.uv).rgb, alpha);
    }
    """
}
