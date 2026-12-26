// Accounts and equity: equity now by type, the equity curve, the drawdown, one row per account
// with its running balance. Nudges and the day plan have their own small screens here too.
import Charts
import SwiftUI

struct AccountsView: View {
    @Environment(Client.self) private var client
    @State private var accounts: [Account]?
    @State private var equity: Equity?
    @State private var error: String?
    @State private var asOf: Date?
    @State private var showRetired = false

    /// The answer carries every account; the switch only says which of them show.
    private var shown: [Account] { (accounts ?? []).filter { showRetired || !$0.retired } }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                StaleBanner(asOf)
                if let e = equity {
                    Card {
                        CardTitle("Equity now", trailing: e.excluded > 0 ? "\(e.excluded) without an anchor" : "")
                        AdaptiveRow(alignment: .firstTextBaseline) {
                            Text(Formatting.balance(e.equityNow)).font(Brand.mono(28, bold: true)).lineLimit(1).minimumScaleFactor(0.5)
                            Spacer()
                            PnlChip(e.dayChange, size: .md)
                        }
                        ForEach(e.byType) { t in
                            AdaptiveRow {
                                HStack(spacing: 8) {
                                    Text(t.label).font(Brand.text(13, relativeTo: .footnote)).foregroundStyle(Brand.fgMuted)
                                    Text("\(t.accounts)").font(Brand.mono(11)).foregroundStyle(Brand.fgSubtle)
                                }
                                Spacer()
                                Text(Formatting.balance(t.total)).font(Brand.mono(13))
                            }
                        }
                    }
                    if e.series.count > 1 {
                        Card {
                            CardTitle("Equity curve", trailing: "since \(e.series.first?.date ?? "")")
                            Chart(e.series, id: \.date) { p in
                                if let d = Formatting.parseDay(p.date, tz: client.tz) {
                                    LineMark(x: .value("day", d), y: .value("equity", p.equity)).foregroundStyle(Brand.accent)
                                }
                            }
                            .chartYScale(domain: .automatic(includesZero: false))
                            .chartXAxis { AxisMarks(values: .automatic(desiredCount: 4)) { _ in AxisValueLabel(format: .dateTime.month(.abbreviated)) } }
                            .chartYAxis { AxisMarks { v in AxisGridLine(); AxisValueLabel { if let y = v.as(Double.self) { Text(Formatting.axis(y)) } } } }
                            .frame(height: 140)
                        }
                    }
                    Card(keyline: e.drawdown.underwater ? Brand.neg : nil) {
                        CardTitle("Drawdown")
                        StatStrip(stats: [
                            .init(label: "max", value: Formatting.money(-e.drawdown.maxDrawdown), color: Brand.negText),
                            .init(label: "days", value: "\(e.drawdown.maxDrawdownDays)"),
                            .init(label: "current", value: e.drawdown.underwater ? Formatting.money(-e.drawdown.currentDrawdown) : "none", color: e.drawdown.underwater ? Brand.negText : Brand.fgMuted),
                        ])
                        if let peak = e.drawdown.maxDrawdownPeakAt, let trough = e.drawdown.maxDrawdownTroughAt {
                            Text("Max from \(Formatting.day(peak, tz: client.tz)) to \(Formatting.day(trough, tz: client.tz))\(e.drawdown.maxDrawdownRecoverAt.map { ", recovered \(Formatting.day($0, tz: client.tz))" } ?? ", not recovered")")
                                .font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                        }
                        if e.drawdown.underwater, let p = e.drawdown.peakAt {
                            Text("Underwater since \(Formatting.day(p, tz: client.tz))").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.negText)
                        }
                    }
                }
                if accounts != nil {
                    Card {
                        CardTitle("Accounts", trailing: "\(shown.count)")
                        ForEach(shown) { a in
                            NavigationLink(value: Route.account(a.id)) { AccountRow(account: a) }.buttonStyle(.plain)
                            if a.id != shown.last?.id { Divider() }
                        }
                        Toggle("Show retired", isOn: $showRetired).font(Brand.text(13, relativeTo: .footnote)).tint(Brand.accent)
                    }
                } else {
                    LoadState(error: error)
                }
            }
            .padding(16)
        }
        .background(Brand.bg)
        .navigationTitle("Accounts")
        .navigationBarTitleDisplayMode(.inline)
        .refreshable { await load(fresh: true) }
        .task { await load() }
        .reloadsOnChange { await load() }
        .reloadsWhenLive(asOf != nil) { await load() }
    }

    private func load(fresh: Bool = false) async {
        async let a = client.accounts(fresh: fresh)
        async let e = client.equity(fresh: fresh)
        do {
            let (al, el) = try await (a, e)
            accounts = al.value
            equity = el.value
            asOf = el.asOf ?? al.asOf
            error = nil
        } catch {
            self.error = LoadState.error(error, showing: accounts != nil)
        }
    }
}

struct AccountRow: View {
    let account: Account
    var body: some View {
        let a = account
        VStack(alignment: .leading, spacing: 4) {
            AdaptiveRow(alignment: .firstTextBaseline) {
                Text(a.name).font(Brand.text(14, weight: .medium, relativeTo: .subheadline)).lineLimit(1).truncationMode(.middle).foregroundStyle(a.retired ? Brand.fgMuted : Brand.fg)
                Spacer(minLength: 8)
                Text(Formatting.balance(a.balance?.balance)).font(Brand.mono(14)).lineLimit(1).minimumScaleFactor(0.6).foregroundStyle(a.balance == nil ? Brand.fgSubtle : Brand.fg).layoutPriority(1)
            }
            AdaptiveRow(spacing: 6) {
                if let f = a.firm { Pill(f, .sunken) }
                Pill.accountType(a)
                if a.retired { Pill("retired", .retired) }
                if a.excludedFromStats { Pill("excluded", .sunken) }
                Spacer()
                if let d = a.dayNet { PnlChip(d, size: .sm) }
            }
            if a.needsSetup {
                Text("Not set up yet: confirm it under Accounts in the web app.").font(Brand.text(11, relativeTo: .caption2)).foregroundStyle(Brand.warnText)
            }
            if let b = a.balance {
                Text("as of \(b.asOf) · anchor \(b.anchorDate)").font(Brand.text(11, relativeTo: .caption2)).foregroundStyle(Brand.fgSubtle)
            } else {
                Text("no balance anchor").font(Brand.text(11, relativeTo: .caption2)).foregroundStyle(Brand.warnText)
            }
        }
        .padding(.vertical, 4)
        .contentShape(Rectangle()) // the whole row takes the tap, the gap in the middle too
    }
}

/// Today's nudges (or any day's) with the seen state; a swipe marks one seen.
struct NudgesView: View {
    @Environment(Client.self) private var client
    @State private var list: NudgeList?
    @State private var error: String?
    @State private var asOf: Date?

    var body: some View {
        List {
            StaleBanner(asOf)
            if let l = list {
                if l.items.isEmpty {
                    LoadState(loading: false, empty: "No nudges today", symbol: "bell.slash", detail: "The guardrail had nothing to say.")
                }
                ForEach(l.items) { n in NudgeRow(nudge: n, tz: client.tz) }
            } else {
                LoadState(error: error)
            }
        }
        .listStyle(.plain)
        .background(Brand.bg)
        .scrollContentBackground(.hidden)
        .navigationTitle("Nudges")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            if let l = list, l.unseen > 0 {
                Button("All seen") { Task { try? await client.markSeen(l.items.filter(\.unseen).map(\.id)); await load() } }
            }
        }
        .refreshable { await load(fresh: true) }
        .task { await load() }
        .reloadsOnChange { await load() }
        .reloadsWhenLive(asOf != nil) { await load() }
    }

    private func load(fresh: Bool = false) async {
        do {
            let l = try await client.nudges(day: "today", fresh: fresh)
            list = l.value
            asOf = l.asOf
            error = nil
        } catch {
            self.error = LoadState.error(error, showing: list != nil)
        }
    }
}

/// The day plan as the guardrail reads it; editing it comes with the writes phase.
struct PlanView: View {
    @Environment(Client.self) private var client
    @State private var editing = false
    @State private var useDraft = false
    @State private var aiBusy = false
    @State private var aiError: String?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                if let t = client.today {
                    StaleBanner(client.todayAsOf)
                    if client.aiReady || t.plan.draft?.has == true {
                        draftCard(t)
                    }
                    if let p = t.plan.plan {
                        Card {
                            CardTitle("Plan for \(Formatting.dayLabel(p.day, tz: t.tz))", trailing: p.bias.label)
                            StatStrip(stats: [
                                .init(label: "max trades", value: p.maxTrades.map(String.init) ?? Formatting.unknown),
                                .init(label: "stop time", value: p.stopTime.isEmpty ? Formatting.unknown : p.stopTime),
                                .init(label: "max loss", value: Formatting.money(p.maxLoss.map { -$0 }), color: Brand.negText),
                            ])
                            if !p.levels.isEmpty {
                                Text("Levels").font(Brand.text(11, weight: .medium, relativeTo: .caption2)).foregroundStyle(Brand.fgSubtle)
                                Text(p.levels).font(Brand.mono(13))
                            }
                            if !p.notes.isEmpty { MarkdownView(source: p.notes) }
                            Text("Written \(Formatting.clock(p.createdAt, tz: t.tz))\(p.updatedAt != p.createdAt ? ", edited \(Formatting.clock(p.updatedAt, tz: t.tz))" : "")").font(Brand.text(11, relativeTo: .caption2)).foregroundStyle(Brand.fgSubtle)
                        }
                        if let o = t.plan.outcome {
                            Card {
                                CardTitle("How it held", trailing: "\(o.held) of \(o.checks.count)")
                                ForEach(o.checks) { c in
                                    HStack(alignment: .firstTextBaseline) {
                                        Image(systemName: c.held ? "checkmark.circle.fill" : "xmark.circle.fill").foregroundStyle(c.held ? Brand.pos : Brand.neg)
                                        VStack(alignment: .leading, spacing: 1) {
                                            Text(c.rule).font(Brand.text(14, relativeTo: .subheadline))
                                            Text(c.actual).font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                                        }
                                    }
                                }
                                if o.writtenLate { Text("Written after the open.").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.warnText) }
                                if o.editedLate { Text("Edited after the open.").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.warnText) }
                            }
                        }
                    } else {
                        ContentUnavailableView {
                            Label("No plan for today", systemImage: "doc.text")
                        } description: {
                            Text("A bias, a max number of trades, a stop time and a max loss, written before the open.")
                        } actions: {
                            Button("Write the plan") { editing = true }.buttonStyle(.borderedProminent)
                        }
                    }
                } else {
                    LoadState(error: client.lastError)
                }
            }
            .padding(16)
        }
        .background(Brand.bg)
        .navigationTitle("Day plan")
        .navigationBarTitleDisplayMode(.inline)
        .refreshable { await client.refreshToday(refresh: true) }
        .toolbar {
            if client.today?.plan.plan != nil { Button("Edit") { editing = true } }
        }
        .sheet(isPresented: $editing, onDismiss: { useDraft = false }) {
            if let t = client.today { PlanEditView(day: t.day, plan: t.plan.plan, draft: useDraft ? t.plan.draft : nil) }
        }
    }

    /// The model's draft of today's plan: asked for here, taken into the editor or discarded.
    @ViewBuilder private func draftCard(_ t: Today) -> some View {
        let d = t.plan.draft
        Card(keyline: Brand.accent) {
            CardTitle("AI draft", trailing: d?.model ?? "")
            if let d, d.pending {
                HStack(spacing: 6) {
                    ProgressView().controlSize(.small)
                    Text("Drafting from your numbers and lessons…").font(Brand.text(13, relativeTo: .footnote)).foregroundStyle(Brand.fgMuted)
                }
            } else if let d, d.has {
                StatStrip(stats: [
                    .init(label: "max trades", value: d.maxTrades.map(String.init) ?? Formatting.unknown),
                    .init(label: "stop time", value: (d.stopTime ?? "").isEmpty ? Formatting.unknown : d.stopTime!),
                    .init(label: "max loss", value: Formatting.money(d.maxLoss.map { -$0 }), color: Brand.negText),
                ])
                if let l = d.levels, !l.isEmpty { Text(l).font(Brand.mono(13)) }
                if let n = d.notes, !n.isEmpty { MarkdownView(source: n) }
                if let r = d.reasons, !r.isEmpty {
                    ForEach(r, id: \.self) { Text("· \($0)").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted) }
                }
                AdaptiveRow(spacing: 14) {
                    Button { useDraft = true; editing = true } label: { Label("Use this draft", systemImage: "checkmark") }.font(Brand.text(14, weight: .medium, relativeTo: .subheadline)).buttonStyle(.tap)
                    Button { Task { await aiDo { try await client.discardDraft(t.day) } } } label: { Text("Discard") }.font(Brand.text(14, relativeTo: .subheadline)).buttonStyle(.tap(Brand.fgMuted))
                    Spacer(minLength: 0)
                }
                .disabled(aiBusy)
            } else {
                Text("A plan drafted from your own numbers and open lessons, for you to edit and save.").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                Button { Task { await aiDo { try await client.draftPlan(t.day) } } } label: { Label(aiBusy ? "Asking…" : "Draft with the AI", systemImage: "sparkles") }.font(Brand.text(14, relativeTo: .subheadline)).buttonStyle(.tap).disabled(aiBusy)
                    .accessibilityIdentifier("draft-plan")
            }
            if let e = d?.error, !e.isEmpty { Text("The last attempt failed: \(e)").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.negText) }
            if let aiError { Text(aiError).font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.negText) }
        }
    }

    private func aiDo(_ work: () async throws -> Void) async {
        aiBusy = true
        defer { aiBusy = false }
        do {
            try await work()
            aiError = nil
        } catch Client.AIError.off {
            aiError = "No AI provider: add your key in the web app's Settings > AI."
        } catch {
            aiError = error.localizedDescription
        }
        await client.refreshToday()
    }
}
