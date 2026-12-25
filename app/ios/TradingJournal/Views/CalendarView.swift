// The calendar: a month of heat cells from /stats/daily with week rows and the month's totals;
// a day opens its stats, trades, note and nudges.
import SwiftUI

struct CalendarView: View {
    @Environment(Client.self) private var client
    @State private var month: Date = .now
    @State private var stats: DailyStats?
    /// The month `stats` is about ("2026-10").
    @State private var shown = ""
    @State private var error: String?
    @State private var asOf: Date?

    private var monthKey: String { String(Formatting.day(month, tz: client.tz).prefix(7)) }

    private var cal: Calendar {
        var c = Calendar(identifier: .gregorian)
        c.timeZone = client.tz
        c.firstWeekday = 2
        return c
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                HStack {
                    Button { shift(-1) } label: { Image(systemName: "chevron.left") }.buttonStyle(.tap).accessibilityLabel("Previous month")
                    Spacer()
                    Text(Formatting.dayLabel(Formatting.day(month, tz: client.tz), tz: client.tz, style: .month)).font(Brand.text(17, weight: .semibold, relativeTo: .title3))
                    Spacer()
                    Button { shift(1) } label: { Image(systemName: "chevron.right") }.buttonStyle(.tap).accessibilityLabel("Next month").disabled(isCurrentMonth)
                }
                StaleBanner(asOf)
                if let s = stats {
                    grid(s)
                    Card {
                        CardTitle("Month")
                        AdaptiveRow(alignment: .firstTextBaseline) {
                            PnlChip(s.totals.net, size: .lg)
                            Spacer()
                            Text("\(s.totals.winDays ?? 0) up · \(s.totals.lossDays ?? 0) down").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                        }
                        StatStrip(stats: [
                            .init(label: "trades", value: "\(s.totals.trades)"),
                            .init(label: "win rate", value: Formatting.percent(s.totals.winRate)),
                            .init(label: "best", value: Formatting.money(s.totals.bestDay?.net), color: Brand.pnl(s.totals.bestDay?.net)),
                            .init(label: "worst", value: Formatting.money(s.totals.worstDay?.net), color: Brand.pnl(s.totals.worstDay?.net)),
                        ])
                    }
                } else {
                    LoadState(error: error)
                }
            }
            .padding(16)
        }
        .background(Brand.bg)
        .navigationTitle("Calendar")
        .navigationBarTitleDisplayMode(.inline)
        .refreshable { await load(fresh: true) }
        .task(id: monthKey) { await load() }
        .reloadsOnChange { await load() }
        .reloadsWhenLive(asOf != nil) { await load() }
    }

    private var isCurrentMonth: Bool { cal.isDate(month, equalTo: .now, toGranularity: .month) }

    private func shift(_ by: Int) {
        if let m = cal.date(byAdding: .month, value: by, to: month) { month = m }
    }

    /// Monday to Friday; the weekend columns come back only for a month that traded on one
    /// (a Sunday evening Globex session booked to the Sunday).
    private func grid(_ s: DailyStats) -> some View {
        let byDay = Dictionary(uniqueKeysWithValues: s.items.map { ($0.date, $0) })
        let scale = s.items.map { abs($0.net) }.max() ?? 0
        let first = cal.date(from: cal.dateComponents([.year, .month], from: month))!
        let days = cal.range(of: .day, in: .month, for: first)!.count
        let today = Formatting.day(.now, tz: client.tz)
        let dates = (1...days).map { cal.date(byAdding: .day, value: $0 - 1, to: first)! }
        func column(_ d: Date) -> Int { (cal.component(.weekday, from: d) + 5) % 7 } // Monday 0 ... Sunday 6
        let weekends = s.items.contains { column(Formatting.parseDay($0.date, tz: client.tz) ?? first) >= 5 }
        let width = weekends ? 7 : 5
        let shown = dates.filter { weekends || column($0) < 5 }
        let lead = shown.first.map(column) ?? 0
        let columns = Array(repeating: GridItem(.flexible(), spacing: 4), count: width)
        return VStack(spacing: 4) {
            HStack(spacing: 4) {
                ForEach(["Mo", "Tu", "We", "Th", "Fr", "Sa", "Su"].prefix(width), id: \.self) { Text($0).font(Brand.text(11, weight: .medium, relativeTo: .caption2)).foregroundStyle(Brand.fgSubtle).frame(maxWidth: .infinity) }
            }
            .dynamicTypeSize(.large) // the grid's faces keep one size
            LazyVGrid(columns: columns, spacing: 4) {
                ForEach(0..<lead, id: \.self) { _ in Color.clear.frame(minHeight: HeatCell.height) }
                ForEach(shown, id: \.self) { date in
                    let key = Formatting.day(date, tz: client.tz)
                    let item = byDay[key]
                    NavigationLink(value: Route.day(key)) {
                        HeatCell(day: cal.component(.day, from: date), net: item?.net, trades: item?.trades ?? 0, scale: scale, isToday: key == today)
                    }
                    .buttonStyle(.plain)
                    .disabled(item == nil && key > today)
                }
            }
        }
    }

    private func load(fresh: Bool = false) async {
        let first = cal.date(from: cal.dateComponents([.year, .month], from: month))!
        let last = cal.date(byAdding: DateComponents(month: 1, day: -1), to: first)!
        let asked = monthKey
        do {
            let l = try await client.dailyStats(from: Formatting.day(first, tz: client.tz), to: Formatting.day(min(last, .now), tz: client.tz), fresh: fresh)
            guard asked == monthKey else { return } // another month by now; its own load follows
            stats = l.value
            shown = asked
            asOf = l.asOf
            error = nil
        } catch {
            guard asked == monthKey else { return }
            if shown != asked { // another month's totals are not shown under this one
                stats = nil
                asOf = nil
            }
            self.error = LoadState.error(error, showing: stats != nil)
        }
    }
}

/// One trading day: its stats, trades, the day note and the nudges.
struct DayView: View {
    let day: String
    @Environment(Client.self) private var client
    @State private var stats: DailyStats?
    @State private var trades: [TradeRow] = []
    @State private var entries: [JournalRow] = []
    @State private var nudges: [Nudge] = []
    @State private var error: String?
    @State private var asOf: Date?
    @State private var writing = false
    @State private var opened: Route?
    @State private var run: DayRunStatus?
    @State private var aiError: String?
    @State private var aiBusy = false

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                StaleBanner(asOf)
                if client.aiReady, stats != nil {
                    DayRunCard(day: day, run: run, busy: aiBusy, error: aiError, start: { Task { await startRun() } }, cancel: { Task { await cancelRun() } })
                }
                if let s = stats?.items.first {
                    Card {
                        CardTitle("Day")
                        PnlChip(s.net, size: .hero)
                        StatStrip(stats: [
                            .init(label: "trades", value: "\(s.trades)"),
                            .wins(s.wins),
                            .losses(s.losses),
                            .init(label: "win rate", value: Formatting.percent(s.winRate)),
                            .init(label: "fees", value: Formatting.fee(s.commission)),
                        ])
                    }
                } else if stats != nil {
                    Card { Text("No trades on this day.").font(Brand.text(14, relativeTo: .subheadline)).foregroundStyle(Brand.fgMuted) }
                } else {
                    LoadState(error: error)
                }
                if stats != nil {
                    Card {
                        CardTitle("Notes", trailing: "\(entries.count)")
                        ForEach(entries) { e in
                            NavigationLink(value: Route.journal(e.id)) { JournalRowView(row: e, tz: client.tz) }.buttonStyle(.plain)
                        }
                        if !entries.contains(where: { $0.scope == .day }) {
                            Button { writing = true } label: { Label("Write the day note", systemImage: "square.and.pencil") }.font(Brand.text(14, relativeTo: .subheadline)).buttonStyle(.tap)
                        }
                    }
                }
                if !nudges.isEmpty {
                    Card(keyline: Brand.warn) {
                        CardTitle("Nudges", trailing: "\(nudges.count)")
                        ForEach(nudges) { n in NudgeRow(nudge: n, tz: client.tz, here: .day(day), inList: false) }
                    }
                }
                if !trades.isEmpty {
                    Card {
                        CardTitle("Trades", trailing: "\(trades.count)")
                        ForEach(trades) { t in
                            NavigationLink(value: Route.trade(t.id)) { TradeRowView(trade: t, tz: client.tz) }.buttonStyle(.plain)
                            if t.id != trades.last?.id { Divider() }
                        }
                    }
                }
            }
            .padding(16)
        }
        .background(Brand.bg)
        .navigationTitle(Formatting.dayLabel(day, tz: client.tz))
        .navigationBarTitleDisplayMode(.inline)
        .refreshable { await load(fresh: true) }
        .task(id: day) { await load() }
        .reloadsOnChange { await load() }
        .reloadsWhenLive(asOf != nil) { await load() }
        .sheet(isPresented: $writing) {
            NewEntryView(scope: .day, date: day, onCreated: { opened = .journal($0.id) }, onExists: { opened = .journal($0) })
        }
        .navigationDestination(item: $opened) { r in
            if case .journal(let j) = r { JournalEntryView(id: j) }
        }
    }

    private func load(fresh: Bool = false) async {
        async let s = client.dailyStats(from: day, to: day, fresh: fresh)
        async let t = client.trades(.init(from: day, to: day), fresh: fresh)
        async let j = client.journal(.init(from: day, to: day), fresh: fresh)
        async let n = client.nudges(day: day, fresh: fresh)
        do {
            // The four together, so the page never counts notes or trades it has not fetched yet.
            let (sl, tl, jl, nl) = try await (s, t, j, n)
            stats = sl.value
            trades = tl.items
            entries = jl.value
            nudges = nl.items
            asOf = sl.asOf
            error = nil
        } catch {
            self.error = LoadState.error(error, showing: stats != nil)
        }
        if client.aiReady, let st = try? await client.dayRunStatus(), st.date == day || st.running || run != nil {
            run = st
        }
    }

    private func startRun() async {
        aiBusy = true
        defer { aiBusy = false }
        do {
            run = try await client.startDayRun(day)
            aiError = nil
        } catch Client.AIError.dayRun {
            aiError = "A day run is going already; wait for it or cancel it."
        } catch Client.AIError.off {
            aiError = "No AI provider: add your key in the web app's Settings > AI."
        } catch {
            aiError = error.localizedDescription
        }
    }

    private func cancelRun() async {
        run = try? await client.cancelDayRun()
    }
}

/// The AI day run on a day's page: start it, watch it, cancel it. Every note of the day
/// is reviewed and the day's synthesis written; the notes list refreshes as each lands.
struct DayRunCard: View {
    let day: String
    let run: DayRunStatus?
    let busy: Bool
    let error: String?
    let start: () -> Void
    let cancel: () -> Void

    var body: some View {
        Card(keyline: Brand.accent) {
            CardTitle("AI", trailing: trailing)
            if let r = run, r.running, r.date == day || r.date == "last" {
                ProgressView(value: Double(r.done ?? 0), total: Double(max(r.total ?? 0, 1))).tint(Brand.accent)
                HStack {
                    Text("\(r.done ?? 0) of \(r.total ?? 0)\((r.current ?? "").isEmpty ? "" : " · \(r.current!)")").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted).lineLimit(1)
                    Spacer()
                    Button("Cancel", action: cancel).font(Brand.text(13, relativeTo: .footnote)).buttonStyle(.tap)
                }
            } else {
                Text("Every note of the day reviewed, and the day's synthesis written to the day note.").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                Button(action: start) { Label(busy ? "Starting…" : "Analyze this day", systemImage: "sparkles") }.font(Brand.text(14, relativeTo: .subheadline)).buttonStyle(.tap).disabled(busy || (run?.running ?? false))
                    .accessibilityIdentifier("analyze-day")
            }
            if let e = run?.err, !e.isEmpty, run?.date == day { Text("The last run failed: \(e)").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.negText) }
            if let error { Text(error).font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.negText) }
        }
    }

    private var trailing: String {
        guard let r = run, r.date == day || r.running else { return "" }
        switch r.state {
        case "running": return "running"
        case "done": return "done"
        case "error": return "failed"
        case "cancelled": return "cancelled"
        default: return ""
        }
    }
}
