import AppKit
import SpriteKit
import StormoKit

enum BlueprintArt {
    static let paperColor = "#f3efe6"
    static let inkColor = "#1c1f26"

    static func texture(_ input: BuildingArt.Input) -> SKTexture {
        Art.texture(input.plan.size) { Draft(ctx: $0).draw(input) }
    }

    private struct Draft {
        let ctx: CGContext
        let ink = Art.color(inkColor)
        let paper = Art.color(paperColor)
        let wash = Art.color("#ebe6da", 0.6)

        func local(_ x: CGFloat, _ y: CGFloat, angle: CGFloat = 0, _ draw: () -> Void) {
            ctx.saveGState()
            ctx.translateBy(x: x, y: y)
            ctx.rotate(by: angle)
            draw()
            ctx.restoreGState()
        }

        func line(_ x: CGFloat, _ y: CGFloat, _ u: CGFloat, _ v: CGFloat, width: CGFloat = 1) {
            Art.line(ctx, CGPoint(x: x, y: y), CGPoint(x: u, y: v), ink, width: width)
        }

        func box(_ r: CGRect, radius: CGFloat = 0) {
            Art.fill(ctx, r, wash, radius: radius)
            Art.stroke(ctx, r, ink, width: 1, radius: radius)
        }

        func box(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat, radius: CGFloat = 0) {
            box(CGRect(x: x, y: y, width: w, height: h), radius: radius)
        }

        func circle(_ x: CGFloat, _ y: CGFloat, _ radius: CGFloat) {
            let r = CGRect(x: x - radius, y: y - radius, width: radius * 2, height: radius * 2)
            ctx.setFillColor(wash)
            ctx.setStrokeColor(ink)
            ctx.setLineWidth(1)
            ctx.fillEllipse(in: r)
            ctx.strokeEllipse(in: r)
        }

        func label(_ text: String, _ x: CGFloat, _ y: CGFloat, title: Bool = false,
                   width: CGFloat = .greatestFiniteMagnitude, color: String = BlueprintArt.inkColor) {
            let s = Art.attributed(text, Art.font(title ? 12.5 : 8.5, weight: title ? .semibold : .medium,
                                                  mono: !title), Art.nsColor(color), kern: title ? 1.6 : 0.6)
            local(x, y) {
                let scale = min(1, width / max(1, s.size().width))
                ctx.scaleBy(x: scale, y: scale)
                s.draw(at: .zero)
            }
        }

        func draw(_ input: BuildingArt.Input) {
            let plan = input.plan
            let bounds = CGRect(origin: .zero, size: plan.size)
            Art.fill(ctx, bounds, paper)
            let grid = Art.color("#dfd8c9", 0.7)
            for x in stride(from: CGFloat(28), to: bounds.width, by: 28) {
                Art.line(ctx, CGPoint(x: x, y: 12), CGPoint(x: x, y: bounds.height - 12), grid, width: 0.5)
            }
            for y in stride(from: CGFloat(28), to: bounds.height, by: 28) {
                Art.line(ctx, CGPoint(x: 12, y: y), CGPoint(x: bounds.width - 12, y: y), grid, width: 0.5)
            }
            walls(plan, bounds)
            for room in plan.offices {
                let r = room.rect
                label(input.look.shortName(room.unit.name).uppercased(), r.minX + 18, r.minY + 14,
                      title: true, width: r.width - 130)
                wallSymbol(room.wall, in: r)
            }
            for zone in plan.zones { zoneFurniture(zone) }
            server(plan, count: input.agents.count)
            lobby(plan)
            for ws in plan.workstations {
                let count = ws.agent.flatMap { input.agents[$0] }.map { input.look.desk(for: $0).apps.count } ?? 1
                workstation(ws, monitors: count)
            }
            indices(bounds)
        }

        func indices(_ r: CGRect) {
            for (i, row) in ["A1", "B1", "C1", "D1"].enumerated() {
                let fraction = (CGFloat(i) + 0.5) / 4
                let x = r.width * fraction, y = r.height * fraction
                for edge in [CGFloat(0), r.height - 12] {
                    label("A\(i + 1)", x - 6, edge, color: "#4a4f5a")
                    line(x - 10, edge + 3, x - 10, edge + 10, width: 0.7)
                }
                for edge in [CGFloat(0), r.width - 12] {
                    local(edge, y + 6, angle: -.pi / 2) {
                        label(row, 0, 0, color: "#4a4f5a")
                    }
                    line(edge + 3, y - 10, edge + 10, y - 10, width: 0.7)
                }
            }
        }

        // Each band occupies the actual space between two rooms. The facade is inset
        // from the sheet edge to reserve an uninterrupted strip for drawing indices.
        func section(_ r: CGRect) {
            Art.fill(ctx, r, paper)
            ctx.saveGState()
            ctx.clip(to: r)
            ctx.setStrokeColor(Art.color(BlueprintArt.inkColor, 0.55))
            ctx.setLineWidth(0.7)
            for x in stride(from: r.minX - r.height, through: r.maxX, by: 5) {
                ctx.move(to: CGPoint(x: x, y: r.maxY))
                ctx.addLine(to: CGPoint(x: x + r.height, y: r.minY))
            }
            ctx.strokePath()
            ctx.restoreGState()
            Art.stroke(ctx, r, ink, width: 1.2)
        }

        func walls(_ p: FloorPlan, _ bounds: CGRect) {
            let frame = bounds.insetBy(dx: 13, dy: 13)
            for hall in p.halls.values {
                for x in [hall.minX - 6, hall.maxX] {
                    section(CGRect(x: x, y: frame.minY, width: 6, height: frame.height))
                }
            }
            for r in p.offices.map(\.rect) + [p.server] where r.maxY < p.lobby.maxY - 1 {
                section(CGRect(x: max(r.minX, frame.minX), y: r.maxY,
                               width: min(r.maxX, frame.maxX) - max(r.minX, frame.minX), height: 6))
            }
            for x in [frame.minX, frame.maxX - 6] {
                section(CGRect(x: x, y: frame.minY, width: 6, height: frame.height))
            }
            for y in [frame.minY, frame.maxY - 6] {
                section(CGRect(x: frame.minX, y: y, width: frame.width, height: 6))
            }
            for room in p.offices {
                for w in room.windows {
                    if w.height > w.width {
                        local(room.side == .left ? frame.minX + 6 : frame.maxX, w.minY, angle: .pi / 2) {
                            glazing(w.height)
                        }
                    } else {
                        local(w.minX, w.midY < p.server.minY ? frame.minY : frame.maxY - 6) { glazing(w.width) }
                    }
                }
                verticalDoor(room.door, opensLeft: room.side == .left)
            }
            for (side, r) in p.lobbyDoors { verticalDoor(r, opensLeft: side == .right) }
            let d = p.serverDoor
            local(d.minX, d.minY) { pairedDoor(d.width, thickness: d.height) }
            let e = p.entrance
            local(e.minX, frame.maxY - 6) { pairedDoor(e.width, thickness: 6) }
        }

        func glazing(_ length: CGFloat) {
            Art.fill(ctx, CGRect(x: 0, y: -0.4, width: length, height: 6.8), paper)
            for y in [CGFloat(0), 3, 6] { line(0, y, length, y, width: 0.7) }
            line(0, 0, 0, 6)
            line(length, 0, length, 6)
        }

        func verticalDoor(_ r: CGRect, opensLeft: Bool) {
            local(opensLeft ? r.minX : r.maxX, r.minY, angle: .pi / 2) {
                if opensLeft { ctx.scaleBy(x: 1, y: -1) }
                pairedDoor(r.height, thickness: r.width)
            }
        }

        func pairedDoor(_ width: CGFloat, thickness: CGFloat) {
            swing(width / 2, thickness: thickness)
            local(width, 0) {
                ctx.scaleBy(x: -1, y: 1)
                swing(width / 2, thickness: thickness)
            }
        }

        func swing(_ radius: CGFloat, thickness: CGFloat) {
            Art.fill(ctx, CGRect(x: 0, y: -0.6, width: radius, height: thickness + 1.2), paper)
            line(0, 0, 0, thickness)
            line(0, 0, 0, -radius, width: 1.3)
            ctx.setStrokeColor(ink)
            ctx.setLineWidth(0.9)
            ctx.addArc(center: .zero, radius: radius, startAngle: -.pi / 2, endAngle: 0, clockwise: false)
            ctx.strokePath()
        }

        func chair(_ x: CGFloat, _ y: CGFloat, angle: CGFloat = 0, scale: CGFloat = 1) {
            local(x, y, angle: angle) {
                ctx.scaleBy(x: scale, y: scale)
                box(-16, -13, 32, 26, radius: 6)
                box(-17, 10, 34, 5, radius: 2.5)
                for side in [CGFloat(-19), 19] { line(side, -6, side, 7) }
            }
        }

        func workstation(_ ws: FloorPlan.Workstation, monitors: Int) {
            let desk = CGRect(x: ws.rect.minX + 4, y: ws.rect.minY, width: 148, height: 62)
            let seat = OfficeGeometry.chair(ws)
            if ws.agent == nil {
                ctx.saveGState()
                ctx.setLineDash(phase: 0, lengths: [4, 3])
                for r in [desk, seat] { Art.stroke(ctx, r, Art.color("#6b7280"), width: 0.8, radius: 3) }
                ctx.restoreGState()
                return
            }
            box(desk, radius: 2)
            chair(seat.midX, seat.midY)
            for m in OfficeGeometry.monitors(ws, count: monitors) {
                local(m.rect.midX, m.rect.midY, angle: m.angle) {
                    let w = m.rect.width, h = m.rect.height
                    box(-w / 2, -h / 2, w, h, radius: 1)
                    box(-w / 2 + 3, -h / 2 + 3, w - 6, h - 6)
                    line(-6, h / 2 + 2, 6, h / 2 + 2)
                }
            }
            local(desk.minX, desk.minY) {
                box(57, 44, 34, 9, radius: 1)
                line(60, 48, 87, 48, width: 0.7)
                box(96, 43, 6, 10, radius: 3)
                mug(16, 18)
                local(132, 36, angle: -0.22) {
                    box(-7, -10, 14, 20)
                    line(-4, -9, -4, 9)
                }
            }
        }

        func mug(_ x: CGFloat, _ y: CGFloat) {
            box(x + 3, y - 2, 4, 4, radius: 1.5)
            circle(x, y, 4)
        }

        func shelves(_ x: CGFloat, _ y: CGFloat, width: CGFloat) {
            box(x, y, width, 11)
            for i in stride(from: CGFloat(5), to: width - 4, by: 6) {
                line(x + i, y + 1, x + i + 1, y + 10, width: 0.9)
            }
        }

        func studio() {
            ctx.setLineWidth(1)
            ctx.setStrokeColor(ink)
            ctx.move(to: CGPoint(x: -36, y: 10))
            ctx.addQuadCurve(to: CGPoint(x: -22, y: -12), control: CGPoint(x: -36, y: -12))
            ctx.addLine(to: CGPoint(x: 22, y: -12))
            ctx.addQuadCurve(to: CGPoint(x: 36, y: 10), control: CGPoint(x: 36, y: -12))
            ctx.strokePath()
            for i in -1...1 {
                local(CGFloat(i) * 22, 3, angle: CGFloat(i) * 0.45) {
                    box(-2, -4, 4, 4)
                    line(0, 0, -5, 7)
                    line(-5, 7, 5, 7)
                    line(5, 7, 0, 0)
                }
            }
        }

        func sofa(_ r: CGRect) {
            box(r, radius: 2)
            let seat = r.insetBy(dx: 5, dy: 3)
            box(seat)
            line(seat.midX, seat.minY, seat.midX, seat.maxY - 4)
            line(seat.minX, seat.maxY - 4, seat.maxX, seat.maxY - 4)
        }

        func wallSymbol(_ kind: String, in r: CGRect) {
            local(r.maxX - 68, r.minY + 33) {
                switch kind {
                case "shelves": shelves(-36, -8, width: 72)
                case "map":
                    label("N", -30, -16)
                    line(-26, -4, -26, 12)
                    line(-26, -4, -30, 5)
                    line(-30, 5, -22, 5)
                    line(-22, 5, -26, -4)
                    for i in 0..<3 {
                        let x = CGFloat(i) * 9, y = i.isMultiple(of: 2) ? CGFloat(2) : -2
                        line(x, y - 6, x + 9, -y - 6)
                        line(x, y + 8, x + 9, -y + 8)
                        line(x, y - 6, x, y + 8)
                    }
                    line(27, -8, 27, 6)
                case "moodboard":
                    // A pin board on the wall (the studio console belongs to the room's studio zone).
                    box(-36, -11, 62, 3)
                    for (i, x) in [-30, -14, 2, 16].enumerated() {
                        box(CGFloat(x), -6 + CGFloat(i % 2) * 2, 11, 9)
                        circle(CGFloat(x) + 5.5, -6 + CGFloat(i % 2) * 2, 1.2)
                    }
                    label("PIN BOARD", -24, 8)
                case "board":
                    box(-36, -11, 62, 3)
                    sofa(CGRect(x: -26, y: -4, width: 52, height: 12))
                    box(14, 8, 12, 12)
                default: break
                }
            }
        }

        func table(_ x: CGFloat, _ y: CGFloat, radius: CGFloat) {
            circle(x, y, radius)
            for i in 0..<4 {
                local(x, y, angle: .pi / 4 + CGFloat(i) * .pi / 2) {
                    chair(0, radius + 7, scale: 0.42)
                }
            }
        }

        func zoneFurniture(_ zone: FloorPlan.Zone) {
            local(zone.rect.midX, zone.rect.midY) {
                switch zone.kind {
                case .library:
                    shelves(-44, -33, width: 88)
                    chair(-10, 12, angle: .pi / 4)
                    circle(19, 6, 9)
                case .huddle: table(0, 0, radius: 19)
                case .studio:
                    studio()
                    box(-23, 22, 46, 12)
                    label("CONSOLE", -19, 22)
                case .lounge:
                    sofa(CGRect(x: -46, y: -24, width: 90, height: 23))
                    box(21, -1, 23, 22)
                    box(-23, 13, 32, 16, radius: 1)
                }
            }
        }

        func server(_ p: FloorPlan, count: Int) {
            let r = p.server
            label("SWARM CORE", r.minX + 18, r.minY + 14, title: true)
            let rackTop = p.racks.map { $0.rect.minY }.min() ?? r.midY
            let center = CGPoint(x: r.midX, y: (r.minY + 13 + rackTop) / 2)
            OfficeTheme.drawStormoSpiral(ctx, in: CGRect(center: center, size: CGSize(width: 78, height: 78)))
            for rack in p.racks {
                box(rack.rect)
                box(rack.rect.insetBy(dx: 3, dy: 3))
                let units = rack.kind == .fleet ? OfficeGeometry.blades(rack, count: count) : OfficeGeometry.rackUnits(rack)
                for u in units {
                    box(u)
                    line(u.minX + 3, u.minY + 3, u.minX + 3, u.maxY - 3)
                    line(u.maxX - 3, u.minY + 3, u.maxX - 3, u.maxY - 3)
                }
            }
            local(p.dock.x, p.dock.y) {
                line(-10, 0, -22, -12, width: 0.8)
                line(-22, -12, -54, -12, width: 0.8)
                label("DOCK", -52, -23)
            }
        }

        func lobby(_ p: FloorPlan) {
            label("COMMONS / LOBBY", p.lobby.minX + 18, p.lobby.minY + 14, title: true)
            for r in [p.counter, p.fridge, p.sink, p.espresso, p.cooler, p.coffeeTable] { box(r, radius: 1) }
            line(p.fridge.minX + 3, p.fridge.midY, p.fridge.maxX - 3, p.fridge.midY)
            circle(p.sink.midX, p.sink.midY, 1.5)
            circle(p.cooler.midX, p.cooler.midY, 6)
            mug(p.espresso.maxX + 8, p.espresso.midY)
            label("ESPRESSO BAR", p.counter.minX + 3, p.counter.maxY + 3)
            sofa(p.sofa)
            for r in p.cafeTables { table(r.midX, r.midY, radius: r.width / 2) }
            for r in p.clocks where p.lobby.contains(r) {
                local(r.midX, r.midY) {
                    circle(0, 0, 11)
                    for i in 0..<12 {
                        local(0, 0, angle: CGFloat(i) * .pi / 6) { line(0, -10, 0, -8.5, width: 0.7) }
                    }
                }
            }
        }
    }
}
