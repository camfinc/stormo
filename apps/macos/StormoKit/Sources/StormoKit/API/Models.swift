import Foundation

// The core's HTTP API (docs/api.md). Decoding is lenient where the engine may add or omit fields:
// optional fields stay optional, so a newer core still decodes.

/// The API version this app speaks; a core or CLI outside this range is refused.
public enum StormoAPI {
    public static let supported: ClosedRange<Int> = 1...1
}

/// `GET /health`.
public struct Health: Codable, Sendable, Equatable {
    public var status: String
    public var service: String
    public var login: String
    public var planLimitedUntil: String?
    /// Absent on cores older than API 1.
    public var version: String?
    public var api: Int?
}

/// `GET /api/core`: which binary and which instance a running core is.
public struct CoreInfo: Codable, Sendable, Equatable {
    public struct Instance: Codable, Sendable, Equatable {
        public var root: String
        public var name: String
        public var org: String
        public var slug: String
    }
    public var service: String
    public var version: String
    public var api: Int
    public var pid: Int
    public var exe: String
    public var port: Int
    public var startedAt: String
    public var instance: Instance
}

/// `GET /api/instance`: the instance's look.
public struct InstanceLook: Codable, Sendable, Equatable {
    public struct Clock: Codable, Sendable, Equatable {
        public var city: String
        public var tz: String
    }
    public struct Unit: Codable, Sendable, Equatable {
        public var hue: String?
        public var wall: String?
        public var floor: String?
        public var desk: Desk?
        /// The agent who leads the unit: an office of their own beside the unit's ("Head of …").
        public var head: String? = nil
        /// The room styled as one (focus | creative | calm | library | social), its decor and
        /// pictures (office.units.<unit>.mood, decor, frames).
        public var mood: String? = nil
        public var decor: [String]? = nil
        public var frames: [String]? = nil
    }
    public var name: String
    public var org: String
    public var slug: String
    public var clocks: [Clock]
    public var units: [String: Unit]
    /// Storeys, ground floor first: the unit ids on each (stormo.yaml office.floors). Nil from a core
    /// that predates it; empty for one floor.
    public var floors: [[String]]? = nil
}

public struct Desk: Codable, Sendable, Equatable {
    public var props: [String]?
    public var app: String?
    public var apps: [String]?
    public var screens: Int?
    public var side: String?
}

public struct Sprite: Codable, Sendable, Equatable {
    public var skin: String?
    public var hair: String?
    public var shirt: String?
    public var pants: String?
    public var hairStyle: String?
    public var accessory: String?

    enum CodingKeys: String, CodingKey {
        case skin, hair, shirt, pants, accessory
        case hairStyle = "hair_style"
    }

    public init(skin: String? = nil, hair: String? = nil, shirt: String? = nil, pants: String? = nil, hairStyle: String? = nil, accessory: String? = nil) {
        self.skin = skin
        self.hair = hair
        self.shirt = shirt
        self.pants = pants
        self.hairStyle = hairStyle
        self.accessory = accessory
    }
}

/// What the agent's engine reports while it runs (null when it is down or did not answer).
public struct Activity: Codable, Sendable, Equatable {
    public struct Platform: Codable, Sendable, Equatable {
        public var state: String
        public var needsAttention: Bool
    }
    public var activeAgents: Int
    public var gatewayBusy: Bool
    public var source: String?
    public var runningJobs: [String]?
    public var lastJobAt: String?
    public var lastActive: String?
    public var platforms: [String: Platform]?
    public var polledAt: String?

    public init(activeAgents: Int, gatewayBusy: Bool, source: String? = nil) {
        self.activeAgents = activeAgents; self.gatewayBusy = gatewayBusy; self.source = source
    }
}

/// The office's timeline for one agent (docs/core.md §3). Times are epoch milliseconds.
public struct OfficeState: Codable, Sendable, Equatable {
    public var activity: String
    public var phase: String
    public var start: Int64
    public var end: Int64?
    public var from: String?
    public var slot: Int
    public var label: String
    public var working: Bool
    public var seq: Int

    public init(activity: String, phase: String, start: Int64, end: Int64?, from: String?, slot: Int, label: String, working: Bool, seq: Int) {
        self.activity = activity; self.phase = phase; self.start = start; self.end = end; self.from = from
        self.slot = slot; self.label = label; self.working = working; self.seq = seq
    }
}

public struct FleetUnit: Codable, Sendable, Equatable, Identifiable {
    public var id: String
    public var name: String
    public var description: String?

    public init(id: String, name: String, description: String? = nil) {
        self.id = id; self.name = name; self.description = description
    }
}

public struct FleetAgent: Codable, Sendable, Equatable, Identifiable {
    public var id: String
    public var name: String
    public var unit: String
    public var role: String?
    public var model: String?
    public var localModel: String?
    public var channels: [String]?
    public var optionalChannels: [String]?
    public var avatar: Bool?
    public var desk: Desk?
    public var sprite: Sprite?
    public var activity: Activity?
    /// running | starting | stopped | exited | restarting | unknown
    public var state: String
    public var health: String?
    public var detail: String?
    public var endpoint: String?
    public var lastNap: String?
    public var napIntervalSeconds: Int?
    public var pendingLearnings: Int?
    public var pendingSkills: Int?
    /// Runtime schedules and settings proposals.
    public var pendingChanges: Int?
    public var office: OfficeState?
    /// The agent's containers together (agent + nap), while running locally.
    public var usage: ContainerUsage?
    /// Its live wire to the core (pkg/link); nil when it never linked.
    public var link: AgentLink?

    public init(id: String, name: String, unit: String, state: String, office: OfficeState? = nil) {
        self.id = id; self.name = name; self.unit = unit; self.state = state; self.office = office
    }
}

/// An agent's link to the core: `connected`, or `lost` since a time; where it runs; what it holds.
public struct AgentLink: Codable, Sendable, Equatable {
    public var state: String
    public var placement: String?
    /// Epoch milliseconds: connected or lost since.
    public var since: Int64
    public var lastSeen: Int64
    /// Hook deliveries and queued messages waiting in the agent's spool.
    public var buffered: Int

    public var isConnected: Bool { state == "connected" }

    /// "connected · vps", "lost · local"
    public var summary: String { [state, placement].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ") }
}

public struct ContainerUsage: Codable, Sendable, Equatable {
    /// Percent of one CPU (200 = two CPUs busy).
    public var cpuPercent: Double
    public var memBytes: Int64
    public var memLimitBytes: Int64

    public init(cpuPercent: Double, memBytes: Int64, memLimitBytes: Int64) {
        self.cpuPercent = cpuPercent; self.memBytes = memBytes; self.memLimitBytes = memLimitBytes
    }

    /// "2.4%"
    public var cpuText: String { cpuPercent.formatted(.number.precision(.fractionLength(1))) + "%" }
    /// "312 MB"
    public var memText: String { memBytes.formatted(.byteCount(style: .memory)) }
}

public struct RobotNote: Codable, Sendable, Equatable {
    public struct Changed: Codable, Sendable, Equatable {
        public var learning: Int
        public var state: Int
        public var raw: Int
    }
    public var agent: String
    public var takenAt: String?
    public var reason: String?
    public var changed: Changed?
    public var removed: Int?
    public var naps: Int?
    public var at: Int64?
}

public struct RobotState: Codable, Sendable, Equatable {
    public var phase: String
    public var from: String?
    public var target: String?
    public var start: Int64?
    public var end: Int64?
    public var seq: Int?
    public var note: RobotNote?
    public var log: [RobotNote]?
    public var queue: [String]?

    public init(phase: String, from: String? = nil, target: String? = nil, start: Int64? = nil, end: Int64? = nil, seq: Int? = nil) {
        self.phase = phase; self.from = from; self.target = target; self.start = start; self.end = end; self.seq = seq
    }
}

public struct AgentUsage: Codable, Sendable, Equatable {
    public var requests: Int
    public var ok: Int
    public var errors: Int
    public var rateLimited: Int
    public var inputTokens: Int
    public var cachedTokens: Int
    public var outputTokens: Int
    public var lastAt: String?
    public var lastStatus: Int?
}

/// Sign in with ChatGPT's notice and the OpenAI pages it points to. The core serves the same pages as
/// `termsUrl` / `docsUrl`; these stand in when no core answers. The engine does not judge whether a
/// use complies with OpenAI's terms: it shows them before a sign-in.
public enum ChatGPTPlanTerms {
    public static let notice = "Using a ChatGPT plan through Sign in with ChatGPT is governed by OpenAI's terms and documentation. Making sure your use complies is your responsibility: read them before you sign in."
    public static let terms = URL(string: "https://openai.com/policies/sign-in-with-chatgpt-terms/")!
    public static let docs = URL(string: "https://developers.openai.com/siwc/token-sharing-open-source")!
}

/// The gateway as `/api/fleet` carries it (no account).
public struct GatewaySummary: Codable, Sendable, Equatable {
    public var login: String
    public var planLimitedUntil: String?
    public var manageUsageUrl: String?
    /// OpenAI's Sign in with ChatGPT terms and plan-usage docs (absent from an older core).
    public var termsUrl: String?
    public var docsUrl: String?
    public var inflight: Int
    public var queued: Int
    public var concurrency: Int
    public var usage: [String: AgentUsage]?
    public var active: [String: Int]?
}

/// `GET /api/agents/<id>/timeline`: the agent's hook events, newest first.
public struct AgentTimeline: Codable, Sendable, Equatable {
    public struct Entry: Codable, Sendable, Equatable {
        /// RFC 3339.
        public var at: String
        public var event: String
        public var tool: String?

        /// "Ran read_file", "Turn started": the event in words.
        public var words: String {
            let tool = tool.flatMap { $0.isEmpty ? nil : $0 }
            switch event {
            case "pre_tool_call": return "Started \(tool ?? "a tool")"
            case "post_tool_call": return "Finished \(tool ?? "a tool")"
            default:
                let e = event.replacingOccurrences(of: "_", with: " ")
                return (e.prefix(1).uppercased() + e.dropFirst()) + (tool.map { " · \($0)" } ?? "")
            }
        }
    }
    public var agent: String
    public var entries: [Entry]
}

/// `GET /api/fleet`.
public struct Fleet: Codable, Sendable, Equatable {
    public var polledAt: String?
    public var units: [FleetUnit]
    public var agents: [FleetAgent]
    /// The core's clock, epoch milliseconds.
    public var now: Int64
    public var robot: RobotState?
    public var gateway: GatewaySummary
}

/// `GET /api/gateway`.
/// One ChatGPT connection's sign-in in `/api/gateway` (`connections`).
public struct GatewayConnection: Codable, Sendable, Equatable, Identifiable {
    public var name: String
    public var login: String
    public var account: String?
    public var planLimitedUntil: String?
    public var inflight: Int
    public var queued: Int
    public var concurrency: Int
    public var id: String { name }

    public init(name: String, login: String, account: String?, planLimitedUntil: String?, inflight: Int, queued: Int, concurrency: Int) {
        self.name = name
        self.login = login
        self.account = account
        self.planLimitedUntil = planLimitedUntil
        self.inflight = inflight
        self.queued = queued
        self.concurrency = concurrency
    }
}

public struct GatewayStatus: Codable, Sendable, Equatable {
    public struct Model: Codable, Sendable, Equatable {
        public var id: String
        public var displayName: String?
        public var contextLength: Int?

        enum CodingKeys: String, CodingKey {
            case id
            case displayName = "display_name"
            case contextLength = "context_length"
        }
    }
    public var login: String
    public var account: String?
    /// Every ChatGPT connection the core serves (absent from an older core).
    public var connections: [GatewayConnection]?
    public var manageUsageUrl: String?
    /// OpenAI's Sign in with ChatGPT terms and plan-usage docs (absent from an older core).
    public var termsUrl: String?
    public var docsUrl: String?
    public var planLimitedUntil: String?
    public var inflight: Int
    public var queued: Int
    public var concurrency: Int
    public var models: [Model]?
    public var usage: [String: AgentUsage]?
    public var active: [String: Int]?
}
