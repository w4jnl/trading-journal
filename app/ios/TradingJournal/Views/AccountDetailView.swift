// One account: its running balance, the anchors it rests on (add one, delete one), and its trades.
import SwiftUI

struct AccountDetailView: View {
    let accountId: Int
    @Environment(Client.self) private var client
    @State private var account: Account?
    @State private var error: String?
    @State private var asOf: Date?
    @State private var adding = false
    @State private var deleting: BalanceAnchor?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                StaleBanner(asOf)
                if let a = account {
                    Card {
                        HStack(spacing: 6) {
                            Text(a.name).font(Brand.text(17, weight: .semibold, relativeTo: .title3)).lineLimit(1).truncationMode(.middle)
                            Spacer()
                        }
                        FlowLayout(spacing: 6) {
                            if let f = a.firm { Pill(f, .sunken) }
                            Pill.accountType(a)
                            if a.retired { Pill("retired", .retired) }
                            if a.excludedFromStats { Pill("excluded from stats", .sunken) }
                        }
                        if a.needsSetup {
                            Text("Not set up yet: confirm it under Accounts in the web app.").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.warnText)
                        }
                        AdaptiveRow(alignment: .firstTextBaseline) {
                            Text(Formatting.balance(a.balance?.balance)).font(Brand.mono(28, bold: true)).lineLimit(1).minimumScaleFactor(0.5).foregroundStyle(a.balance == nil ? Brand.fgSubtle : Brand.fg)
                            Spacer()
                            if let d = a.dayNet { PnlChip(d, size: .md) }
                        }
                        if let b = a.balance {
                            Text("as of \(b.asOf), from the anchor of \(b.anchorDate)\(b.unchangedSinceAnchor ? " (no trades since)" : " plus the trades since")").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
                        } else {
                            Text("No balance anchor yet: add the balance your broker shows on a day and the journal carries it forward with the trades.").font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.warnText)
                        }
                    }
                    Card {
                        CardTitle("Balance anchors", trailing: "\(a.balance?.anchors.count ?? 0)")
                        ForEach(a.balance?.anchors ?? []) { an in
                            AdaptiveRow {
                                Text(an.date).font(Brand.mono(13)).lineLimit(1)
                                if !an.note.isEmpty { Text(an.note).font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted).lineLimit(1) }
                                Spacer(minLength: 0)
                                Text(Formatting.balance(an.balance)).font(Brand.mono(13)).lineLimit(1)
                                Button { deleting = an } label: { Image(systemName: "trash") }
                                    .buttonStyle(.tap(Brand.fgMuted))
                                    .accessibilityLabel("Delete the anchor of \(an.date)")
                            }
                        }
                        Button { adding = true } label: { Label("Add a balance", systemImage: "plus.circle") }.font(Brand.text(14, relativeTo: .subheadline)).buttonStyle(.tap)
                    }
                    NavigationLink(value: Route.accountTrades(a.id)) {
                        Card {
                            HStack {
                                Label("Trades on this account", systemImage: "list.bullet.rectangle").font(Brand.text(14, weight: .medium, relativeTo: .subheadline))
                                Spacer()
                                Image(systemName: "chevron.right").foregroundStyle(Brand.fgSubtle)
                            }
                        }
                    }
                    .buttonStyle(.plain)
                } else {
                    LoadState(error: error)
                }
            }
            .padding(16)
        }
        .background(Brand.bg)
        .navigationTitle(account?.name ?? "Account")
        .navigationBarTitleDisplayMode(.inline)
        .refreshable { await load(fresh: true) }
        .task(id: accountId) { await load() }
        .reloadsOnChange { await load() }
        .reloadsWhenLive(asOf != nil) { await load() }
        .sheet(isPresented: $adding) {
            if let a = account {
                BalanceAddView(account: a) { saved in account = saved }
            }
        }
        .confirmationDialog("Delete this anchor?", isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }), titleVisibility: .visible) {
            Button("Delete", role: .destructive) {
                if let an = deleting { Task { await delete(an) } }
                deleting = nil
            }
        } message: {
            if let an = deleting { Text("The balance of \(an.date) comes off the record; the running balance follows the remaining anchors.") }
        }
    }

    private func load(fresh: Bool = false) async {
        do {
            let all = try await client.accounts(fresh: fresh)
            account = all.value.first { $0.id == accountId }
            asOf = all.asOf
            error = account == nil ? "Not your account" : nil
        } catch {
            self.error = LoadState.error(error, showing: account != nil)
        }
    }

    private func delete(_ an: BalanceAnchor) async {
        do {
            try await client.deleteBalance(account: accountId, anchor: an.id)
            await load()
        } catch {
            self.error = error.localizedDescription
        }
    }
}

struct BalanceAddView: View {
    let account: Account
    var onSaved: (Account) -> Void = { _ in }
    @Environment(Client.self) private var client
    @Environment(\.dismiss) private var dismiss
    @State private var date: Date = .now
    @State private var balance = ""
    @State private var note = ""
    @State private var busy = false
    @State private var error: String?

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    DatePicker("Day", selection: $date, in: ...Date.now, displayedComponents: .date)
                    LabeledContent("Balance") {
                        TextField("0.00", text: $balance).keyboardType(.decimalPad).multilineTextAlignment(.trailing).font(Brand.mono(15))
                    }
                    TextField("Note (optional)", text: $note)
                } footer: {
                    Text("The balance the broker showed at the end of that day, in \(account.currency). The journal adds the trades since.")
                }
                if let error { Text(error).font(Brand.text(13, relativeTo: .footnote)).foregroundStyle(Brand.negText) }
            }
            .discardGuard(!balance.isEmpty || !note.isEmpty)
            .navigationTitle("Add a balance")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button(busy ? "Saving…" : "Save") { Task { await save() } }.disabled(busy || PlanMath.parse(balance) == nil)
                }
            }
        }
    }

    private func save() async {
        guard let v = PlanMath.parse(balance) else { return }
        busy = true
        defer { busy = false }
        do {
            let saved = try await client.addBalance(account: account.id, BalanceAnchorAdd(date: Formatting.day(date, tz: client.tz), balance: v, note: note))
            onSaved(saved)
            dismiss()
        } catch {
            self.error = error.localizedDescription
        }
    }
}
