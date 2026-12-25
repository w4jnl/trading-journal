// Today: the realised P&L as the hero, the open positions with their unrealised, the day plan's
// budget, the nudges, equity, and the cumulative line. Fed by Client.today over the stream.
import Charts
import SwiftUI

struct TodayView: View {
    @Environment(Client.self) private var client
    @Environment(Settings.self) private var settings

    var body: some View {
        ScrollView {
            if let t = client.today {
                VStack(alignment: .leading, spacing: 12) {
                    StaleBanner(client.todayAsOf)
                    hero(t)
                    if !t.positions.isEmpty { positions(t) }
                    plan(t)
                    if !t.nudges.items.isEmpty { nudges(t) }
                    if !t.curve.isEmpty { curve(t) }
                    equity(t)
                }
                .padding(16)
            } else if client.connection == .off {
                ContentUnavailableView("Not paired", systemImage: "iphone.and.arrow.forward", description: Text("Pair this phone with the journal from its Settings page."))
            } else {
                LoadState(error: client.lastError)
            }
        }
        .background(Brand.bg)
        .refreshable { await client.refreshToday(refresh: true) }
        .navigationTitle(client.today.map { Formatting.dayLabel($0.day, tz: $0.tz) } ?? "Today")
        .navigationBarTitleDisplayMode(.inline)
        .connectionSubtitle()
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button { Task { await client.refreshToday(refresh: true) } } label: { Label("Refresh", systemImage: "arrow.clockwise") }
                    .keyboardShortcut("r", modifiers: .command)
            }
            ToolbarItem(placement: .topBarTrailing) {
                NavigationLink(value: Route.nudges) {
                    Image(systemName: "bell").overlay(alignment: .topTrailing) {
                        if let n = client.today?.nudges.unseen, n > 0 {
                            Text("\(n)").font(Brand.text(11, weight: .bold, relativeTo: .caption2)).foregroundStyle(.white).padding(2).background(Brand.neg).clipShape(Circle()).offset(x: 6, y: -6)
                        }
                    }
                }
                .accessibilityLabel(client.today.map { $0.nudges.unseen > 0 ? "Nudges, \($0.nudges.unseen) unseen" : "Nudges" } ?? "Nudges")
            }
        }
    }

    // MARK: cards

    private func hero(_ t: Today) -> some View {
        Card {
            HStack(alignment: .firstTextBaseline) {
                CardTitle("Today", trailing: t.session.inRth ? "RTH" : t.session.inGlobex ? "Globex" : "closed")
            }
            PnlChip(t.stats.net, size: .hero)
            AdaptiveRow {
                Text("open").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                PnlChip(t.positions.isEmpty ? nil : t.unrealized.total, size: .md, dashed: t.unrealized.stale)
                if t.unrealized.stale { Text("stale").font(Brand.text(11, relativeTo: .caption2)).foregroundStyle(Brand.fgSubtle) }
                if t.unrealized.unpriced > 0 { Text("\(t.unrealized.unpriced) unpriced").font(Brand.text(11, relativeTo: .caption2)).foregroundStyle(Brand.fgSubtle) }
            }
            StatStrip(stats: [
                .init(label: "trades", value: "\(t.stats.trades)"),
                .wins(t.stats.wins),
                .losses(t.stats.losses),
                .init(label: "win rate", value: Formatting.percent(t.stats.winRate)),
                .init(label: "fees", value: Formatting.fee(t.stats.commission)),
            ])
            if let last = t.lastTrade {
                NavigationLink(value: Route.trade(last.id)) {
                    AdaptiveRow {
                        Text("last").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                        Text("\(last.symbolRoot) \(last.direction.label)").font(Brand.text(13, weight: .medium, relativeTo: .footnote))
                        PnlChip(last.netPnl, size: .sm)
                        Text(Formatting.clock(last.exitTime, tz: t.tz)).font(Brand.mono(12)).foregroundStyle(Brand.fgMuted)
                        Spacer()
                        Image(systemName: "chevron.right").font(.caption).foregroundStyle(Brand.fgSubtle)
                    }
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            } else if let fill = t.lastFillAt {
                Text("last fill \(Formatting.clock(fill, tz: t.tz))").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
            }
        }
    }

    /// The open positions; one row per decision, the legs summed, when trades are grouped by set.
    private func positions(_ t: Today) -> some View {
        let rows = settings.tradesBySet ? t.positions.foldedBySet() : t.positions
        return Card {
            CardTitle("Open positions", trailing: "\(rows.count)")
            ForEach(rows) { p in
                NavigationLink(value: Route.position(account: p.accountId, symbol: p.symbol)) {
                    PositionRow(position: p, tz: t.tz)
                }
                .buttonStyle(.plain)
                if p.id != rows.last?.id { Divider() }
            }
        }
    }

    private func plan(_ t: Today) -> some View {
        NavigationLink(value: Route.plan) {
            Card(keyline: t.plan.plan == nil ? Brand.warn : nil) {
                CardTitle("Day plan", trailing: t.plan.plan.map { $0.bias.label } ?? "")
                if let p = t.plan.plan {
                    AdaptiveRow {
                        if let m = t.plan.maxTrades {
                            Text("\(t.plan.tradesUsed) of \(m) trades").font(Brand.mono(13))
                                .foregroundStyle(t.plan.tradesUsed >= m ? Brand.negText : Brand.fg)
                        } else {
                            Text("\(t.plan.tradesUsed) trades").font(Brand.mono(13))
                        }
                        Spacer()
                        if !p.stopTime.isEmpty { Text("stop \(p.stopTime)").font(Brand.mono(13)).foregroundStyle(Brand.fgMuted) }
                    }
                    if let f = t.plan.lossFraction, let m = t.plan.maxLoss {
                        ProgressView(value: f).tint(f >= 1 ? Brand.neg : f >= 0.8 ? Brand.warn : Brand.accent)
                        Text("\(Formatting.money(-t.plan.lossUsed)) of \(Formatting.money(-m)) max loss").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                    }
                    if let o = t.plan.outcome {
                        FlowLayout(spacing: 6) {
                            ForEach(o.checks) { c in
                                Pill(c.key.replacingOccurrences(of: "-", with: " "), c.held ? .success : .error)
                            }
                        }
                    }
                } else {
                    Text("No plan yet").font(Brand.text(15, relativeTo: .body)).foregroundStyle(Brand.warnText)
                    Text("Write a bias, a max number of trades, a stop time and a max loss before the open.").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                }
            }
        }
        .buttonStyle(.plain)
    }

    private func nudges(_ t: Today) -> some View {
        Card(keyline: t.nudges.unseen > 0 ? Brand.warn : nil) {
            CardTitle("Nudges", trailing: t.nudges.unseen > 0 ? "\(t.nudges.unseen) unseen" : "")
            ForEach(t.nudges.items.prefix(3)) { n in
                NudgeRow(nudge: n, tz: t.tz, inList: false)
            }
            if t.nudges.items.count > 3 {
                NavigationLink("All of today's nudges", value: Route.nudges).font(Brand.text(13, relativeTo: .footnote))
            }
        }
    }

    private func curve(_ t: Today) -> some View {
        Card {
            CardTitle("Cumulative P&L")
            let final = t.curve.last?.net ?? 0
            let color = final < 0 ? Brand.neg : Brand.pos
            Chart(t.curve, id: \.t) { p in
                LineMark(x: .value("time", p.t), y: .value("net", p.net)).foregroundStyle(color).interpolationMethod(.stepEnd)
                AreaMark(x: .value("time", p.t), y: .value("net", p.net)).foregroundStyle(color.opacity(0.16)).interpolationMethod(.stepEnd)
            }
            .chartXAxis { AxisMarks(values: .automatic(desiredCount: 4)) { v in AxisValueLabel(format: .dateTime.hour().minute()) } }
            .chartYAxis { AxisMarks(position: .leading) { v in AxisGridLine(); AxisValueLabel { if let y = v.as(Double.self) { Text(Formatting.axis(y)) } } } }
            .frame(height: 140)
        }
    }

    private func equity(_ t: Today) -> some View {
        NavigationLink(value: Route.accounts) {
            Card {
                CardTitle("Equity", trailing: t.equity.known ? "" : "no balances yet")
                AdaptiveRow(alignment: .firstTextBaseline) {
                    Text(Formatting.balance(t.equity.known ? t.equity.now : nil)).font(Brand.mono(24, bold: true)).lineLimit(1).minimumScaleFactor(0.5)
                    Spacer()
                    PnlChip(t.equity.known ? t.equity.dayChange : nil, size: .md)
                }
                if !t.equity.byType.isEmpty {
                    Text(t.equity.byType.map { "\($0.label) \(Formatting.balance($0.total))" }.joined(separator: " · ")).font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                }
                if t.equity.underwater {
                    // The gap is all-time, not today's: name the high it is measured from.
                    let gap = Formatting.money(-t.equity.currentDrawdown)
                    let line = t.equity.peakAt.map { "\(gap) below the \(Formatting.dayLabel(Formatting.day($0, tz: client.tz), tz: client.tz)) peak" } ?? "drawdown \(gap)"
                    Text(line).font(Brand.mono(12)).foregroundStyle(Brand.negText)
                }
            }
        }
        .buttonStyle(.plain)
    }
}

/// One open position: symbol, direction, size at average, last, unrealised, the stop distance.
struct PositionRow: View {
    let position: Position
    let tz: TimeZone

    var body: some View {
        let p = position
        VStack(alignment: .leading, spacing: 4) {
            AdaptiveRow {
                Text(p.symbol).font(Brand.text(15, weight: .semibold, relativeTo: .body))
                Pill.direction(p.direction)
                if p.setLegs.count > 1 { Pill("×\(p.setLegs.count)", .group) }
                if p.addedFills > 0 { Pill("scaled in ×\(p.addedFills)", .sunken) }
                Spacer()
                PnlChip(p.unrealized, size: .md, dashed: p.stale)
            }
            AdaptiveRow(spacing: 10) {
                Text("\(Formatting.qty(p.qty)) @ \(Formatting.price(p.avgEntry, tickSize: p.tickSize))").font(Brand.mono(12))
                if let last = p.lastPrice { Text("last \(Formatting.price(last, tickSize: p.tickSize))").font(Brand.mono(12)).foregroundStyle(Brand.fgMuted) }
                Spacer()
                if p.beyondStop {
                    Text("through stop").font(Brand.text(11, weight: .medium, relativeTo: .caption2)).foregroundStyle(Brand.negText)
                } else if let ticks = p.ticksToStop {
                    Text("\(Formatting.ticks(ticks)) to stop").font(Brand.text(11, relativeTo: .caption2)).foregroundStyle(Brand.fgMuted)
                } else {
                    Text("no stop").font(Brand.text(11, weight: .medium, relativeTo: .caption2)).foregroundStyle(Brand.warnText)
                }
            }
            Text(p.accountLabel).font(Brand.text(11, relativeTo: .caption2)).foregroundStyle(Brand.fgSubtle).lineLimit(1)
        }
        .padding(.vertical, 4)
        .contentShape(Rectangle())
    }
}

/// How serious a nudge or a coach's line is: a triangle for a warning, a dot for a remark, so the
/// colour is not the only thing that says it.
struct SeverityMark: View {
    let warning: Bool
    var body: some View {
        Image(systemName: warning ? "exclamationmark.triangle.fill" : "circle.fill")
            .font(Brand.text(warning ? 11 : 7, relativeTo: .caption2))
            .foregroundStyle(warning ? Brand.warn : Brand.info)
            .accessibilityLabel(warning ? "Warning" : "Note")
    }
}

/// A nudge: its title, detail and lesson, a link to the screen it points at, and while it is
/// unseen a Seen button. In a List a trailing swipe offers Seen as well; a card in a ScrollView
/// passes `inList: false`, since a swipe there opens and never closes (SwiftUI's swipe actions
/// belong to List rows) and the trader saw a button that seemed to do nothing.
struct NudgeRow: View {
    let nudge: Nudge
    let tz: TimeZone
    /// The screen showing the row; a nudge that points at it is not a link.
    var here: Route? = nil
    var inList = true
    @Environment(Client.self) private var client

    var body: some View {
        let n = nudge
        let route = Route.of(n)
        let row = Group {
            if route == here {
                label
            } else {
                NavigationLink(value: route) { label }
            }
        }
        .buttonStyle(.plain)
        if inList {
            row.swipeActions(edge: .trailing) {
                if n.unseen {
                    Button("Seen") { Task { try? await client.markSeen(n.id) } }.tint(Brand.accent)
                }
            }
        } else {
            row
        }
    }

    private var label: some View {
        let n = nudge
        return VStack(alignment: .leading, spacing: 3) {
            HStack(alignment: .firstTextBaseline) {
                SeverityMark(warning: n.isWarning)
                Text(n.title).font(Brand.text(14, weight: n.unseen ? .semibold : .regular, relativeTo: .subheadline))
                Spacer()
                Text(Formatting.clock(n.createdAt, tz: tz)).font(Brand.mono(11)).foregroundStyle(Brand.fgSubtle)
            }
            Text(n.detail).font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted).lineLimit(3)
            if let l = n.lesson, !l.isEmpty {
                Text("Your lesson: \(l)").font(Brand.text(12, relativeTo: .caption)).italic().foregroundStyle(Brand.fgMuted).lineLimit(2)
            }
            if n.unseen {
                HStack {
                    Spacer()
                    Button { Task { try? await client.markSeen(n.id) } } label: {
                        Label("Seen", systemImage: "checkmark")
                            .font(Brand.text(12, weight: .semibold, relativeTo: .caption))
                            .foregroundStyle(Brand.accentText)
                            .padding(.horizontal, 10).padding(.vertical, 5)
                            .background(Brand.accentSoft, in: Capsule())
                    }
                    .buttonStyle(.tap)
                    .accessibilityLabel("Mark seen")
                }
            }
        }
        .padding(.vertical, 4)
        .contentShape(Rectangle())
    }
}
