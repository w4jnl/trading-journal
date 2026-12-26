// The day plan before the open, and the plan on an open position with the risk mirrored live.
import SwiftUI

struct PlanEditView: View {
    let day: String
    let plan: DayPlan?
    @Environment(Client.self) private var client
    @Environment(\.dismiss) private var dismiss
    @State private var draft: DayPlanSave
    @State private var maxTrades = ""
    @State private var maxLoss = ""
    @State private var busy = false
    @State private var error: String?
    /// When the fields opened from a draft kept on this phone: the time it was kept.
    @State private var keptAt: Date?
    /// The plan as the sheet opened on it, or as last kept on this phone: what differs from it is
    /// nowhere else yet.
    @State private var safe: DayPlanSave?

    private var draftKey: String { Drafts.key(plan: day) }

    /// The plan as the fields stand.
    private var fields: DayPlanSave {
        var d = draft
        d.maxTrades = Int(maxTrades.trimmingCharacters(in: .whitespaces)) ?? 0
        d.maxLoss = PlanMath.parse(maxLoss) ?? 0
        return d
    }

    /// Puts a plan in the fields, as the state nothing is lost against.
    private func show(_ d: DayPlanSave) {
        draft = d
        maxTrades = d.maxTrades > 0 ? String(d.maxTrades) : ""
        maxLoss = Formatting.field(d.maxLoss)
        safe = fields
    }

    /// What switching the stop time on starts from: the session's close in the trading timezone.
    private var close: String { client.today.map { Formatting.clock($0.session.rthEnd, tz: $0.tz) } ?? "16:00" }

    /// A model's draft, when given, fills the rules, levels and notes the plan does not have.
    /// A draft kept on this phone (a save that met no answer) comes before both.
    init(day: String, plan: DayPlan?, draft ai: PlanDraft? = nil) {
        self.day = day
        self.plan = plan
        var d = DayPlanSave(day: day, plan: plan)
        if let kept = Drafts.load(DayPlanSave.self, Drafts.key(plan: day)) {
            d = kept.value
            _keptAt = State(initialValue: kept.at)
        } else if let ai {
            if let m = ai.maxTrades, m > 0 { d.maxTrades = m }
            if let s = ai.stopTime, !s.isEmpty { d.stopTime = s }
            if let l = ai.maxLoss, l > 0 { d.maxLoss = l }
            if let l = ai.levels, !l.isEmpty { d.levels = l }
            if let n = ai.notes, !n.isEmpty { d.notes = n }
        }
        d.stopTime = StopTime.clean(d.stopTime)
        _draft = State(initialValue: d)
    }

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    Picker("Bias", selection: $draft.bias) {
                        Text("none").tag(Bias.none)
                        Text("long").tag(Bias.long)
                        Text("short").tag(Bias.short)
                        Text("neutral").tag(Bias.neutral)
                        Text("flat").tag(Bias.flat)
                    }
                    .pickerStyle(.segmented)
                    LabeledContent("Max trades") {
                        TextField("none", text: $maxTrades).keyboardType(.numberPad).multilineTextAlignment(.trailing).font(Brand.mono(15))
                    }
                    Toggle("Stop time", isOn: Binding(get: { !draft.stopTime.isEmpty }, set: { draft.stopTime = $0 ? close : "" })).tint(Brand.accent)
                    if let at = StopTime.date(draft.stopTime) {
                        DatePicker("No new trades after", selection: Binding(get: { at }, set: { draft.stopTime = StopTime.text($0) }), displayedComponents: .hourAndMinute)
                            .environment(\.timeZone, .gmt)
                    }
                    LabeledContent("Max loss") {
                        TextField("none", text: $maxLoss).keyboardType(.decimalPad).multilineTextAlignment(.trailing).font(Brand.mono(15))
                    }
                } header: {
                    Text("Rules for \(Formatting.dayLabel(day, tz: client.tz))")
                } footer: {
                    if let keptAt {
                        HStack {
                            Text("A draft kept on this phone at \(StaleBanner.when(keptAt, tz: client.tz)); not saved to the journal yet.")
                            Button("Discard it") {
                                show(DayPlanSave(day: day, plan: plan))
                                Drafts.clear(draftKey)
                                self.keptAt = nil
                            }
                        }
                    } else {
                        Text("The guardrail measures the day against these: a trade over the max, a fill after the stop time, a loss past the budget. Empty clears a rule.")
                    }
                }
                Section("Levels") {
                    TextEditor(text: $draft.levels).font(Brand.mono(13)).frame(minHeight: 70).accessibilityLabel("Levels")
                }
                Section("Notes") {
                    TextEditor(text: $draft.notes).font(Brand.text(15, relativeTo: .body)).frame(minHeight: 100).accessibilityLabel("Notes")
                }
                if let error { Text(error).font(Brand.text(13, relativeTo: .footnote)).foregroundStyle(Brand.negText) }
            }
            .navigationTitle(plan == nil ? "Write the plan" : "Edit the plan")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) { Button(busy ? "Saving…" : "Save") { Task { await save() } }.disabled(busy) }
            }
            .discardGuard(safe.map { $0 != fields } ?? false)
            .onAppear { if safe == nil { show(draft) } }
        }
    }

    private func save() async {
        draft = fields
        busy = true
        defer { busy = false }
        do {
            _ = try await client.savePlan(draft)
            Drafts.clear(draftKey)
            dismiss()
        } catch {
            if Client.isReachability(error) {
                Drafts.save(draft, draftKey)
                safe = draft
                keptAt = .now
                self.error = "The journal is out of reach. Your plan is kept on this phone; save again when it answers."
            } else {
                self.error = error.localizedDescription
            }
        }
    }
}

/// The numbers behind the position plan editor, pure for the tests.
enum PlanMath {
    /// The money at risk at the position's size, nil without a stop.
    nonisolated static func risk(stop: Double?, position p: Position) -> Double? {
        guard let stop, let avg = p.avgEntry else { return nil }
        return Formatting.risk(avgEntry: avg, stop: stop, qty: p.qty, pointValue: p.pointValue)
    }

    /// Reward over risk, nil without both levels or with a stop at the entry.
    nonisolated static func rewardRisk(stop: Double?, target: Double?, avgEntry: Double?) -> Double? {
        guard let stop, let target, let avg = avgEntry, avg != stop else { return nil }
        return abs((target - avg) / (avg - stop))
    }

    /// A stop on the wrong side of the entry for the direction.
    nonisolated static func stopIsWrongSide(stop: Double?, position p: Position) -> Bool {
        guard let stop, let avg = p.avgEntry else { return false }
        return p.direction == .long ? stop >= avg : p.direction == .short ? stop <= avg : false
    }

    nonisolated static func parse(_ s: String) -> Double? {
        let t = s.replacingOccurrences(of: ",", with: ".").trimmingCharacters(in: .whitespaces)
        return t.isEmpty ? nil : Double(t)
    }
}

struct PositionPlanEditView: View {
    let position: Position
    @Environment(Client.self) private var client
    @Environment(\.dismiss) private var dismiss
    @State private var stop = ""
    @State private var target = ""
    @State private var thesis = ""
    @State private var allLegs = true
    @State private var busy = false
    @State private var error: String?
    /// When the fields opened from a draft kept on this phone: the time it was kept.
    @State private var keptAt: Date?
    /// The fields as the sheet opened on them, or as last kept on this phone: what differs from
    /// them is nowhere else yet.
    @State private var safe: [String]?

    private var fields: [String] { [stop, target, thesis, allLegs ? "all" : "one"] }
    private var stopValue: Double? { PlanMath.parse(stop) }
    private var targetValue: Double? { PlanMath.parse(target) }
    private var draftKey: String { Drafts.key(positionPlan: position.accountId, symbol: position.symbol) }
    private var planBody: PositionPlanSave { PositionPlanSave(stop: stopValue, risk: nil, target: targetValue, thesis: thesis, allLegs: allLegs) }

    var body: some View {
        let p = position
        NavigationStack {
            Form {
                Section {
                    LabeledContent("Stop") {
                        TextField("price", text: $stop).keyboardType(.decimalPad).multilineTextAlignment(.trailing).font(Brand.mono(15))
                    }
                    LabeledContent("Target") {
                        TextField("price", text: $target).keyboardType(.decimalPad).multilineTextAlignment(.trailing).font(Brand.mono(15))
                    }
                    LabeledContent("Risk") {
                        Text(Formatting.money(PlanMath.risk(stop: stopValue, position: p).map { -$0 })).font(Brand.mono(15)).foregroundStyle(stopValue == nil ? Brand.fgSubtle : Brand.negText)
                    }
                    LabeledContent("R:R") {
                        Text(Formatting.ratio(PlanMath.rewardRisk(stop: stopValue, target: targetValue, avgEntry: p.avgEntry))).font(Brand.mono(15))
                    }
                    if PlanMath.stopIsWrongSide(stop: stopValue, position: p) {
                        Text("That stop is on the wrong side of a \(p.direction.label) entry at \(Formatting.price(p.avgEntry, tickSize: p.tickSize)).").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.warnText)
                    }
                } header: {
                    Text("\(p.symbol) \(p.headline)")
                } footer: {
                    if let keptAt {
                        HStack {
                            Text("A draft kept on this phone at \(StaleBanner.when(keptAt, tz: client.tz)); not saved to the journal yet.")
                            Button("Discard it") { fromPosition(); Drafts.clear(draftKey); self.keptAt = nil; safe = fields }
                        }
                    } else {
                        Text("Risk is |entry − stop| × \(Formatting.qty(p.pointValue)) a point × \(Formatting.qty(p.qty)). The server snaps the stop to the \(Formatting.price(p.tickSize, tickSize: p.tickSize)) tick.")
                    }
                }
                Section("Thesis") {
                    TextEditor(text: $thesis).font(Brand.text(15, relativeTo: .body)).frame(minHeight: 80).accessibilityLabel("Thesis")
                }
                if p.setLegs.count > 1 {
                    Section {
                        Toggle("Write it on every leg", isOn: $allLegs).tint(Brand.accent)
                    } footer: {
                        Text("A copied decision on \(p.setLegs.count) accounts: the same plan on each, or this leg only.")
                    }
                }
                if p.hasPlan {
                    Section {
                        Button("Clear the plan", role: .destructive) { stop = ""; target = ""; Task { await save() } }
                    }
                }
                if let error { Text(error).font(Brand.text(13, relativeTo: .footnote)).foregroundStyle(Brand.negText) }
            }
            .navigationTitle(p.hasPlan ? "Edit the plan" : "Set the plan")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button(busy ? "Saving…" : "Save") { Task { await save() } }
                        .disabled(busy || (stopValue == nil && !stop.isEmpty) || (targetValue == nil && !target.isEmpty))
                }
            }
            .discardGuard(safe.map { $0 != fields } ?? false)
            .onAppear {
                guard safe == nil else { return }
                defer { safe = fields }
                if let kept = Drafts.load(PositionPlanSave.self, draftKey) {
                    stop = kept.value.stop.map { Formatting.price($0, tickSize: p.tickSize) } ?? ""
                    target = kept.value.target.map { Formatting.price($0, tickSize: p.tickSize) } ?? ""
                    thesis = kept.value.thesis
                    allLegs = kept.value.allLegs
                    keptAt = kept.at
                } else {
                    fromPosition()
                }
            }
        }
    }

    /// The fields as the position's plan stands.
    private func fromPosition() {
        let p = position
        stop = p.stop.map { Formatting.price($0, tickSize: p.tickSize) } ?? ""
        target = p.target.map { Formatting.price($0, tickSize: p.tickSize) } ?? ""
        thesis = p.thesisText
        allLegs = true
    }

    private func save() async {
        busy = true
        defer { busy = false }
        do {
            _ = try await client.savePositionPlan(account: position.accountId, symbol: position.symbol, planBody)
            Drafts.clear(draftKey)
            dismiss()
        } catch {
            if Client.isReachability(error) {
                Drafts.save(planBody, draftKey)
                safe = fields
                keptAt = .now
                self.error = "The journal is out of reach. Your plan is kept on this phone; save again when it answers."
            } else {
                self.error = error.localizedDescription
            }
        }
    }
}
