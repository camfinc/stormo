import CoreGraphics

/// Walks round the furniture: the shortest way on a fine grid over a room (or the lobby), kept a
/// body's width off everything in the way, then straightened so a walker heads straight for where
/// it can see.
extension FloorPlan {
    /// Grid step and how far a walker keeps off furniture (points).
    static let routeCell: CGFloat = 8, routeClearance: CGFloat = 11

    /// What a walker goes round: `obstacles` when a view set them (Studio 3D measures the
    /// furniture it builds), else the plan's own desks, corners, kitchen and lounge.
    public var walkObstacles: [CGRect] {
        obstacles ?? (workstations.map { CGRect(x: $0.rect.minX + 4, y: $0.rect.minY + 8, width: 148, height: 62) }
            + zones.map(\.rect) + [sofa, coffeeTable, counter, fridge, cooler] + cafeTables + [stairs ?? .zero]).filter { !$0.isEmpty }
    }

    /// From a to b within `area`, round the obstacles, in straight legs across and along the floor
    /// (as every walk on it goes) with as few corners as the way allows. Furniture either end stands
    /// in (a chair, the sofa sat on) does not count. nil when there is no way through.
    func route(_ from: CGPoint, _ to: CGPoint, in area: CGRect) -> [CGPoint]? {
        let cell = Self.routeCell, pad = Self.routeClearance
        // Inside the area by a body's width too: its walls are round it. An end closer to a wall
        // than that (a doorway, the way out) is walked to from the nearest point that is not.
        let walkable = area.insetBy(dx: pad, dy: pad)
        guard walkable.width > cell, walkable.height > cell else { return nil }
        func clamp(_ p: CGPoint) -> CGPoint {
            CGPoint(x: min(max(p.x, walkable.minX + 1), walkable.maxX - 1), y: min(max(p.y, walkable.minY + 1), walkable.maxY - 1))
        }
        let a = clamp(from), b = clamp(to)
        let blocks = walkObstacles.map { $0.insetBy(dx: -pad, dy: -pad) }.filter { !$0.contains(from) && !$0.contains(to) }
        // The grid is laid so that a is a cell's centre: the walk leaves it straight.
        let ox = a.x - ((a.x - area.minX) / cell).rounded(.down) * cell - cell / 2
        let oy = a.y - ((a.y - area.minY) / cell).rounded(.down) * cell - cell / 2
        let cols = Int(((area.maxX - ox) / cell).rounded(.up)), rows = Int(((area.maxY - oy) / cell).rounded(.up))
        guard cols > 1, rows > 1, cols * rows <= 120_000 else { return nil }
        func center(_ i: Int) -> CGPoint { CGPoint(x: ox + (CGFloat(i % cols) + 0.5) * cell, y: oy + (CGFloat(i / cols) + 0.5) * cell) }
        func index(_ p: CGPoint) -> Int {
            let c = min(max(Int((p.x - ox) / cell), 0), cols - 1), r = min(max(Int((p.y - oy) / cell), 0), rows - 1)
            return r * cols + c
        }
        var blocked = (0..<(cols * rows)).map { i in
            let p = center(i)
            return !walkable.contains(p) || blocks.contains { $0.contains(p) }
        }
        let start = index(a), goal = index(b)
        blocked[start] = false
        blocked[goal] = false

        // A* over (cell, heading): a step costs a cell, a turn a few more, so walks keep straight.
        let moves = [(1, 0), (-1, 0), (0, 1), (0, -1)], turn = cell * 3
        let n = cols * rows * 4
        var cost = [CGFloat](repeating: .infinity, count: n), prev = [Int](repeating: -1, count: n)
        var heap = RouteHeap()
        let g = center(goal)
        func guess(_ i: Int) -> CGFloat { let p = center(i); return abs(p.x - g.x) + abs(p.y - g.y) }
        for d in 0..<4 {
            cost[start * 4 + d] = 0
            heap.push(start * 4 + d, guess(start))
        }
        var reached = -1
        while let s = heap.pop() {
            let i = s / 4, d = s % 4
            if i == goal { reached = s; break }
            let c = i % cols, r = i / cols
            for (nd, (dc, dr)) in moves.enumerated() {
                let nc = c + dc, nr = r + dr
                guard nc >= 0, nc < cols, nr >= 0, nr < rows else { continue }
                let ni = nr * cols + nc
                guard !blocked[ni] else { continue }
                let next = ni * 4 + nd, step = cost[s] + cell + (nd == d || i == start ? 0 : turn)
                guard step < cost[next] else { continue }
                cost[next] = step
                prev[next] = s
                heap.push(next, step + guess(ni))
            }
        }
        guard reached >= 0 else { return nil }
        var states = [reached]
        while let last = states.last, prev[last] >= 0 { states.append(prev[last]) }
        var pts = states.reversed().map { center($0 / 4) }
        pts[0] = a
        // The last cell's centre to b: along, then across (b is within the cell).
        if let last = pts.last, last != b { pts += [CGPoint(x: b.x, y: last.y), b] }
        pts = (from != a ? [from, CGPoint(x: a.x, y: from.y)] : []) + pts + (to != b ? [CGPoint(x: to.x, y: b.y), to] : [])
        // Corners only.
        var out: [CGPoint] = []
        for p in pts {
            if let last = out.last, last == p { continue }
            if out.count >= 2 {
                let q = out[out.count - 1], o = out[out.count - 2]
                if (o.x == q.x && q.x == p.x) || (o.y == q.y && q.y == p.y) { out[out.count - 1] = p; continue }
            }
            out.append(p)
        }
        return out
    }
}

/// A binary min-heap of grid cells by priority, for the route search.
struct RouteHeap {
    private var items: [(cell: Int, priority: CGFloat)] = []

    mutating func push(_ cell: Int, _ priority: CGFloat) {
        items.append((cell, priority))
        var i = items.count - 1
        while i > 0 {
            let parent = (i - 1) / 2
            guard items[i].priority < items[parent].priority else { break }
            items.swapAt(i, parent)
            i = parent
        }
    }

    mutating func pop() -> Int? {
        guard !items.isEmpty else { return nil }
        let top = items[0].cell
        let last = items.removeLast()
        guard !items.isEmpty else { return top }
        items[0] = last
        var i = 0
        while true {
            let l = 2 * i + 1, r = l + 1
            var m = i
            if l < items.count, items[l].priority < items[m].priority { m = l }
            if r < items.count, items[r].priority < items[m].priority { m = r }
            guard m != i else { break }
            items.swapAt(i, m)
            i = m
        }
        return top
    }
}
